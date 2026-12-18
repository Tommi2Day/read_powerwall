package cmd

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	log "github.com/sirupsen/logrus"
)

const (
	exampleMQTTUser           = "example-user"
	exampleMQTTPassword       = "example-password"
	exampleMQTTTopic          = "example/status"
	outputTestLoopbackIP      = "127.0.0.1"
	outputTestInstance        = "host"
	victoriaWriteRequestPath  = "/write?precision=s"
	victoriaAuthAndFieldsCase = "path auth and fields"
	outputMQTTPayload         = `{"timestamp": 1700000000, "load": 10.0}`
)

type outputMQTTPacket struct {
	header byte
	body   []byte
}

func readOutputMQTTPacket(r *bufio.Reader) (outputMQTTPacket, error) {
	header, err := r.ReadByte()
	if err != nil {
		return outputMQTTPacket{}, err
	}
	remaining, multiplier := 0, 1
	for i := 0; i < 4; i++ {
		b, err := r.ReadByte()
		if err != nil {
			return outputMQTTPacket{}, err
		}
		remaining += int(b&127) * multiplier
		if b&128 == 0 {
			if remaining > 1<<20 {
				return outputMQTTPacket{}, fmt.Errorf("MQTT packet too large: %d", remaining)
			}
			body := make([]byte, remaining)
			_, err = io.ReadFull(r, body)
			return outputMQTTPacket{header: header, body: body}, err
		}
		multiplier *= 128
	}
	return outputMQTTPacket{}, fmt.Errorf("invalid MQTT remaining length")
}

func readOutputMQTTString(r *bytes.Reader) (string, error) {
	var length uint16
	if err := binary.Read(r, binary.BigEndian, &length); err != nil {
		return "", err
	}
	value := make([]byte, length)
	_, err := io.ReadFull(r, value)
	return string(value), err
}

type outputMQTTExchange struct {
	connect outputMQTTPacket
	second  outputMQTTPacket
	err     error
}

func startOutputMQTTBroker(t *testing.T, connack byte) (int, <-chan outputMQTTExchange) {
	t.Helper()
	listener, err := net.Listen("tcp", outputTestLoopbackIP+":0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := listener.Close(); err != nil {
			t.Errorf("close MQTT test listener: %v", err)
		}
	})
	results := make(chan outputMQTTExchange, 1)
	go runOutputMQTTBroker(listener, connack, results)
	return listener.Addr().(*net.TCPAddr).Port, results
}

func runOutputMQTTBroker(listener net.Listener, connack byte, results chan<- outputMQTTExchange) {
	results <- readOutputMQTTExchange(listener, connack)
}

func readOutputMQTTExchange(listener net.Listener, connack byte) (result outputMQTTExchange) {
	conn, err := listener.Accept()
	if err != nil {
		return outputMQTTExchange{err: err}
	}
	defer func() {
		if err := conn.Close(); err != nil && result.err == nil {
			result.err = err
		}
	}()
	if err := conn.SetDeadline(time.Now().Add(6 * time.Second)); err != nil {
		return outputMQTTExchange{err: err}
	}
	reader := bufio.NewReader(conn)
	connect, err := readOutputMQTTPacket(reader)
	if err != nil {
		return outputMQTTExchange{err: err}
	}
	if _, err := conn.Write([]byte{0x20, 0x02, 0x00, connack}); err != nil {
		return outputMQTTExchange{err: err}
	}
	return readOutputMQTTAfterConnack(conn, reader, connack, connect)
}

func readOutputMQTTAfterConnack(conn net.Conn, reader *bufio.Reader, connack byte, connect outputMQTTPacket) outputMQTTExchange {
	result := outputMQTTExchange{connect: connect}
	if connack != 0 {
		result.second, result.err = readRejectedOutputMQTTPacket(conn, reader)
		return result
	}
	result.second, result.err = readOutputMQTTPacket(reader)
	if result.err == nil {
		if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
			result.err = err
			return result
		}
		_, _ = readOutputMQTTPacket(reader)
	}
	return result
}

func readRejectedOutputMQTTPacket(conn net.Conn, reader *bufio.Reader) (outputMQTTPacket, error) {
	if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		return outputMQTTPacket{}, err
	}
	packet, err := readOutputMQTTPacket(reader)
	if err != nil && err != io.EOF {
		var netErr net.Error
		if !errors.As(err, &netErr) || !netErr.Timeout() {
			return packet, err
		}
	}
	return packet, nil
}

type outputMQTTTestCase struct {
	name      string
	config    map[string]any
	connack   byte
	wantAuth  bool
	wantTopic string
}

func TestOutputMQTTPublish(t *testing.T) {
	tests := []outputMQTTTestCase{
		{name: "defaults without credentials", wantTopic: defaultMQTTTopic},
		{
			name: "credentials and custom topic",
			config: map[string]any{
				mqttUserConfigKey: exampleMQTTUser, mqttPasswordConfigKey: exampleMQTTPassword,
				mqttTopicConfigKey: exampleMQTTTopic,
			},
			wantAuth: true, wantTopic: exampleMQTTTopic,
		},
		{name: "username alone", config: map[string]any{mqttUserConfigKey: exampleMQTTUser}, wantTopic: defaultMQTTTopic},
		{name: "password alone", config: map[string]any{mqttPasswordConfigKey: exampleMQTTPassword}, wantTopic: defaultMQTTTopic},
		{name: "null password", config: map[string]any{mqttUserConfigKey: exampleMQTTUser, mqttPasswordConfigKey: nil}, wantTopic: defaultMQTTTopic},
		{name: "broker rejects credentials", config: map[string]any{mqttUserConfigKey: exampleMQTTUser, mqttPasswordConfigKey: exampleMQTTPassword}, connack: 5, wantAuth: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			exerciseOutputMQTTPublish(t, tt)
		})
	}
}

func exerciseOutputMQTTPublish(t *testing.T, testCase outputMQTTTestCase) {
	t.Helper()
	port, results := startOutputMQTTBroker(t, testCase.connack)
	config := map[string]any{mqttHostConfigKey: outputTestLoopbackIP, mqttPortConfigKey: port}
	for key, value := range testCase.config {
		config[key] = value
	}
	err := logMQTT(config, map[string]any{timestampDataKey: 1700000000, loadReadingKey: 10.0})
	assertOutputMQTTPublishResult(t, testCase.connack, err)
	exchange := receiveOutputMQTTExchange(t, results)
	if exchange.err != nil {
		t.Fatalf("broker: %v", exchange.err)
	}
	assertOutputMQTTConnect(t, testCase.wantAuth, exchange.connect)
	assertOutputMQTTPublish(t, testCase, exchange.second)
}

func assertOutputMQTTPublishResult(t *testing.T, connack byte, err error) {
	t.Helper()
	if connack == 0 {
		if err != nil {
			t.Fatalf("publish: %v", err)
		}
		return
	}
	if err == nil || !strings.Contains(err.Error(), "broker rejected connection") {
		t.Fatalf("expected broker rejection, got %v", err)
	}
	if strings.Contains(err.Error(), exampleMQTTUser) || strings.Contains(err.Error(), exampleMQTTPassword) {
		t.Fatalf("rejection exposed credentials: %v", err)
	}
}

func receiveOutputMQTTExchange(t *testing.T, results <-chan outputMQTTExchange) outputMQTTExchange {
	t.Helper()
	select {
	case exchange := <-results:
		return exchange
	case <-time.After(7 * time.Second):
		t.Fatal("timed out waiting for broker")
		return outputMQTTExchange{}
	}
}

func assertOutputMQTTConnect(t *testing.T, wantAuth bool, packet outputMQTTPacket) {
	t.Helper()
	if packet.header != 0x10 {
		t.Fatalf("CONNECT header = %#x", packet.header)
	}
	reader := bytes.NewReader(packet.body)
	protocol, err := readOutputMQTTString(reader)
	if err != nil || protocol != "MQTT" {
		t.Fatalf("protocol = %q, err = %v", protocol, err)
	}
	assertOutputMQTTVersionAndFlags(t, reader, wantAuth)
	assertOutputMQTTClientID(t, reader)
	if wantAuth {
		assertOutputMQTTCredentials(t, reader)
	}
	if reader.Len() != 0 {
		t.Fatalf("unexpected bytes in CONNECT: %d", reader.Len())
	}
}

func assertOutputMQTTVersionAndFlags(t *testing.T, reader *bytes.Reader, wantAuth bool) {
	t.Helper()
	version, err := reader.ReadByte()
	if err != nil || version != 4 {
		t.Fatalf("protocol version = %d, err = %v", version, err)
	}
	flags, err := reader.ReadByte()
	if err != nil {
		t.Fatal(err)
	}
	wantFlags := byte(0x02)
	if wantAuth {
		wantFlags |= 0xc0
	}
	if flags != wantFlags {
		t.Fatalf("CONNECT flags = %#x, want %#x", flags, wantFlags)
	}
	var keepAlive uint16
	if err := binary.Read(reader, binary.BigEndian, &keepAlive); err != nil || keepAlive != 30 {
		t.Fatalf("keepalive = %d, err = %v", keepAlive, err)
	}
}

func assertOutputMQTTClientID(t *testing.T, reader *bytes.Reader) {
	t.Helper()
	clientID, err := readOutputMQTTString(reader)
	hostname, hostErr := os.Hostname()
	if err != nil || (hostErr == nil && clientID != hostname) {
		t.Fatalf("client ID = %q, hostname = %q, err = %v", clientID, hostname, err)
	}
}

func assertOutputMQTTCredentials(t *testing.T, reader *bytes.Reader) {
	t.Helper()
	user, userErr := readOutputMQTTString(reader)
	password, passwordErr := readOutputMQTTString(reader)
	if userErr != nil || passwordErr != nil || user != exampleMQTTUser || password != exampleMQTTPassword {
		t.Fatalf("invalid credentials in CONNECT (user error %v, password error %v)", userErr, passwordErr)
	}
}

func assertOutputMQTTPublish(t *testing.T, testCase outputMQTTTestCase, packet outputMQTTPacket) {
	t.Helper()
	if testCase.connack != 0 {
		if packet.header>>4 == 3 {
			t.Fatal("broker received PUBLISH after rejection")
		}
		return
	}
	if packet.header != 0x30 {
		t.Fatalf("PUBLISH header = %#x, want QoS 0 and retain false", packet.header)
	}
	reader := bytes.NewReader(packet.body)
	topic, err := readOutputMQTTString(reader)
	if err != nil || topic != testCase.wantTopic {
		t.Fatalf("topic = %q, want %q, err = %v", topic, testCase.wantTopic, err)
	}
	payload, err := io.ReadAll(reader)
	if err != nil || string(payload) != outputMQTTPayload {
		t.Fatalf("payload = %q, err = %v", payload, err)
	}
}

type outputHTTPRequest struct {
	method, uri, contentType, authorization, body string
}

func startOutputHTTPServer(t *testing.T, status int) (*httptest.Server, <-chan outputHTTPRequest) {
	t.Helper()
	requests := make(chan outputHTTPRequest, 10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("reading request: %v", err)
		}
		requests <- outputHTTPRequest{r.Method, r.URL.RequestURI(), r.Header.Get("Content-Type"), r.Header.Get("Authorization"), string(body)}
		w.WriteHeader(status)
	}))
	t.Cleanup(server.Close)
	return server, requests
}

func takeOutputHTTPRequest(t *testing.T, requests <-chan outputHTTPRequest) outputHTTPRequest {
	t.Helper()
	select {
	case request := <-requests:
		return request
	default:
		t.Fatal("expected VictoriaMetrics request")
		return outputHTTPRequest{}
	}
}

func assertNoOutputHTTPRequest(t *testing.T, requests <-chan outputHTTPRequest) {
	t.Helper()
	select {
	case request := <-requests:
		t.Fatalf("unexpected VictoriaMetrics request: %+v", request)
	default:
	}
}

func TestOutputVictoriaMetricsRequests(t *testing.T) {
	hostname, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, path, body, authorization string
		config, data                    map[string]any
	}{
		{
			name: "defaults", path: victoriaWriteRequestPath,
			body: "Tesla,job=dataload,instance=" + escapeLineProtocolKey(hostname, true) + " timestamp=1700000000i,load=1i 1700000000",
			data: map[string]any{timestampDataKey: 1700000000, loadReadingKey: 1},
		},
		{
			name: victoriaAuthAndFieldsCase, path: "/cluster/write?precision=s", authorization: "Basic ZXhhbXBsZS11c2VyOmV4YW1wbGUtcGFzc3dvcmQ=",
			config: map[string]any{measurementConfigKey: "Powerwall", instanceConfigKey: outputTestInstance, timeoutConfigKey: 2, userConfigKey: exampleMQTTUser, passwordConfigKey: exampleMQTTPassword},
			data:   map[string]any{timestampDataKey: 1700000000, loadReadingKey: 123.5, batteryReadingKey: -4.25, percentageReadingKey: 87.6},
			body:   "Powerwall,job=dataload,instance=host timestamp=1700000000i,load=123.5,battery=-4.25,percentage=87.6 1700000000",
		},
		{
			name: "escaping and filtering", path: victoriaWriteRequestPath,
			config: map[string]any{measurementConfigKey: `Powerwall, north\side=1`, jobConfigKey: `custom, zone=west\edge`, instanceConfigKey: `host, id=1\edge`},
			data:   map[string]any{timestampDataKey: 1700000000, `field, name=1\x`: -2, "bool": true, "text": "ignored", "nan": math.NaN(), "inf": math.Inf(1)},
			body:   `Powerwall\,\ north\\side=1,job=custom\,\ zone\=west\\edge,instance=host\,\ id\=1\\edge timestamp=1700000000i,field\,\ name\=1\\x=-2i 1700000000`,
		},
		{
			name: "partial auth omitted", path: victoriaWriteRequestPath,
			config: map[string]any{instanceConfigKey: outputTestInstance, userConfigKey: exampleMQTTUser},
			data:   map[string]any{timestampDataKey: 42.5, loadReadingKey: 1.0},
			body:   "Tesla,job=dataload,instance=host timestamp=42.5,load=1.0 42",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server, requests := startOutputHTTPServer(t, http.StatusNoContent)
			config := map[string]any{urlConfigKey: server.URL}
			if tt.name == victoriaAuthAndFieldsCase {
				config[urlConfigKey] = server.URL + "/cluster///"
			}
			for key, value := range tt.config {
				config[key] = value
			}
			logVictoriaMetrics(config, tt.data)
			request := takeOutputHTTPRequest(t, requests)
			if request.method != http.MethodPost || request.uri != tt.path || request.contentType != "text/plain" || request.authorization != tt.authorization || request.body != tt.body {
				t.Errorf("request = %+v, want POST %s text/plain auth %q body %q", request, tt.path, tt.authorization, tt.body)
			}
			assertNoOutputHTTPRequest(t, requests)
		})
	}
}

func TestOutputVictoriaMetricsDefaultURL(t *testing.T) {
	server, requests := startOutputHTTPServer(t, http.StatusNoContent)
	originalTransport := http.DefaultTransport
	transport := &http.Transport{}
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if address != "victoriametrics:8428" {
			return nil, fmt.Errorf("unexpected address %s", address)
		}
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	http.DefaultTransport = transport
	t.Cleanup(func() {
		http.DefaultTransport = originalTransport
		transport.CloseIdleConnections()
	})
	logVictoriaMetrics(map[string]any{instanceConfigKey: outputTestInstance}, map[string]any{timestampDataKey: 1700000000})
	request := takeOutputHTTPRequest(t, requests)
	if request.uri != victoriaWriteRequestPath || request.body != "Tesla,job=dataload,instance=host timestamp=1700000000i 1700000000" {
		t.Errorf("default URL request = %+v", request)
	}
	assertNoOutputHTTPRequest(t, requests)
}

func TestOutputVictoriaMetricsInvalidInputs(t *testing.T) {
	server, requests := startOutputHTTPServer(t, http.StatusNoContent)
	invalidLabels := []struct {
		name  string
		value any
	}{
		{"empty", ""}, {"whitespace", "   "}, {"null", nil}, {"number", 123}, {"newline", "bad\nlabel"}, {"carriage return", "bad\rlabel"},
	}
	for _, key := range []string{jobConfigKey, instanceConfigKey} {
		for _, label := range invalidLabels {
			t.Run(key+"/"+label.name, func(t *testing.T) {
				logVictoriaMetrics(map[string]any{urlConfigKey: server.URL, key: label.value}, map[string]any{timestampDataKey: 1700000000})
				assertNoOutputHTTPRequest(t, requests)
			})
		}
	}
	for _, tt := range []struct {
		name string
		data map[string]any
	}{
		{"missing timestamp", map[string]any{loadReadingKey: 1}},
		{"boolean timestamp", map[string]any{timestampDataKey: true}},
		{"string timestamp", map[string]any{timestampDataKey: "1700000000"}},
		{"NaN timestamp", map[string]any{timestampDataKey: math.NaN()}},
		{"infinite timestamp", map[string]any{timestampDataKey: math.Inf(1)}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			logVictoriaMetrics(map[string]any{urlConfigKey: server.URL}, tt.data)
			assertNoOutputHTTPRequest(t, requests)
		})
	}
}

func TestOutputVictoriaMetricsErrorsAreNonfatal(t *testing.T) {
	server, requests := startOutputHTTPServer(t, http.StatusInternalServerError)
	config := map[string]any{victoriaMetricsSectionKey: map[string]any{urlConfigKey: server.URL, instanceConfigKey: outputTestInstance}}
	data := map[string]any{timestampDataKey: 1700000000}
	if err := publishOutputs(config, data, defaultOutputWriters()); err != nil {
		t.Fatalf("HTTP error should be nonfatal: %v", err)
	}
	takeOutputHTTPRequest(t, requests)
	assertNoOutputHTTPRequest(t, requests)

	server.Close()
	if err := publishOutputs(config, data, defaultOutputWriters()); err != nil {
		t.Fatalf("connection error should be nonfatal: %v", err)
	}
	config[victoriaMetricsSectionKey] = map[string]any{urlConfigKey: "://invalid"}
	if err := publishOutputs(config, data, defaultOutputWriters()); err != nil {
		t.Fatalf("invalid URL should be nonfatal: %v", err)
	}
}

func TestOutputVictoriaMetricsFailureLoggingUsesConfiguredLevel(t *testing.T) {
	logger := log.StandardLogger()
	oldOutput, oldFormatter, oldLevel, oldReportCaller := logger.Out, logger.Formatter, logger.GetLevel(), logger.ReportCaller
	t.Cleanup(func() {
		logger.SetOutput(oldOutput)
		logger.SetFormatter(oldFormatter)
		logger.SetLevel(oldLevel)
		logger.SetReportCaller(oldReportCaller)
	})

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(server.Close)
	config := map[string]any{urlConfigKey: server.URL, instanceConfigKey: outputTestInstance}
	data := map[string]any{timestampDataKey: 1700000000, loadReadingKey: 1.0}
	var output bytes.Buffer
	if err := configureLogger("error", &output); err != nil {
		t.Fatal(err)
	}
	debug("debug diagnostic should be filtered")
	logVictoriaMetrics(config, data)
	if !strings.Contains(output.String(), "HTTP 500") || strings.Contains(output.String(), "debug diagnostic should be filtered") {
		t.Errorf("error threshold output = %q", output.String())
	}

	output.Reset()
	if err := configureLogger("fatal", &output); err != nil {
		t.Fatal(err)
	}
	logVictoriaMetrics(config, data)
	if output.Len() != 0 {
		t.Errorf("fatal threshold unexpectedly logged error-level failure: %q", output.String())
	}
}

func TestOutputVictoriaMetricsTimeoutIsNonfatal(t *testing.T) {
	canceled := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			return
		}
		select {
		case <-r.Context().Done():
			canceled <- struct{}{}
		case <-time.After(2 * time.Second):
		}
	}))
	t.Cleanup(server.Close)
	config := map[string]any{victoriaMetricsSectionKey: map[string]any{urlConfigKey: server.URL, timeoutConfigKey: 0.1, instanceConfigKey: outputTestInstance}}
	if err := publishOutputs(config, map[string]any{timestampDataKey: 1700000000}, defaultOutputWriters()); err != nil {
		t.Fatalf("timeout should be nonfatal: %v", err)
	}
	select {
	case <-canceled:
	case <-time.After(3 * time.Second):
		t.Fatal("server did not observe a canceled timed-out request")
	}
}

func TestOutputMQTTRejectionStopsVictoriaMetrics(t *testing.T) {
	port, results := startOutputMQTTBroker(t, 5)
	server, requests := startOutputHTTPServer(t, http.StatusNoContent)
	config := map[string]any{
		mqttSectionKey:            map[string]any{mqttHostConfigKey: outputTestLoopbackIP, mqttPortConfigKey: port},
		victoriaMetricsSectionKey: map[string]any{urlConfigKey: server.URL},
	}
	err := publishOutputs(config, map[string]any{timestampDataKey: 1700000000}, defaultOutputWriters())
	if err == nil || !strings.Contains(err.Error(), "broker rejected connection") {
		t.Fatalf("expected MQTT rejection, got %v", err)
	}
	select {
	case exchange := <-results:
		if exchange.err != nil || exchange.second.header>>4 == 3 {
			t.Fatalf("unexpected broker exchange after rejection: %+v", exchange)
		}
	case <-time.After(7 * time.Second):
		t.Fatal("timed out waiting for broker")
	}
	assertNoOutputHTTPRequest(t, requests)
}
