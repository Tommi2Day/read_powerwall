package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
)

const (
	mqttSectionKey            = "mqtt"
	defaultMQTTHost           = mqttSectionKey
	defaultMQTTTopic          = "TESLA-PWGW/status"
	mqttHostConfigKey         = "mqtthost"
	mqttPortConfigKey         = "mqttport"
	mqttTopicConfigKey        = "mqtttopic"
	mqttUserConfigKey         = "mqttuser"
	mqttPasswordConfigKey     = "mqttpass"
	userConfigKey             = "user"
	victoriaMetricsSectionKey = "victoriametrics"
	urlConfigKey              = "url"
	passwordConfigKey         = "password"
	measurementConfigKey      = "measurement"
	timeoutConfigKey          = "timeout"
	timestampDataKey          = "timestamp"
	loadReadingKey            = "load"
	batteryReadingKey         = "battery"
	siteReadingKey            = "site"
	solarReadingKey           = "solar"
	percentageReadingKey      = "percentage"
	instanceConfigKey         = "instance"
	jobConfigKey              = "job"
)

func logMQTT(config, data map[string]any) (result error) {
	host := stringValue(configValue(config, mqttHostConfigKey, defaultMQTTHost), defaultMQTTHost)
	port := intValue(configValue(config, mqttPortConfigKey, 1883), 1883)
	topic := stringValue(configValue(config, mqttTopicConfigKey, defaultMQTTTopic), defaultMQTTTopic)
	username, hasUsername := config[mqttUserConfigKey]
	password, hasPassword := config[mqttPasswordConfigKey]

	hostname, err := os.Hostname()
	if err != nil {
		hostname = "read_powerwall"
	}
	payload, err := encodeReadingsJSON(data)
	if err != nil {
		return err
	}
	address := net.JoinHostPort(strings.Trim(host, "[]"), strconv.Itoa(port))
	options := mqtt.NewClientOptions().
		AddBroker("tcp://" + address).
		SetClientID(hostname).
		SetConnectTimeout(5 * time.Second).
		SetWriteTimeout(5 * time.Second).
		SetKeepAlive(30 * time.Second).
		SetAutoReconnect(false).
		SetConnectRetry(false).
		SetProtocolVersion(4)
	if hasUsername && hasPassword && username != nil && password != nil {
		options.SetUsername(stringValue(username, ""))
		options.SetPassword(stringValue(password, ""))
	}
	client := mqtt.NewClient(options)
	defer func() {
		if client.IsConnected() {
			client.Disconnect(0)
		}
	}()

	debug(fmt.Sprintf("mqtt: Connecting to %s:%d, topic %s", host, port, topic))
	connectToken := client.Connect()
	if !connectToken.WaitTimeout(5 * time.Second) {
		return mqttError(errors.New("timed out waiting for broker CONNACK"), username, password, hasUsername, hasPassword)
	}
	if err := connectToken.Error(); err != nil {
		return mqttError(fmt.Errorf("broker rejected connection: %w", err), username, password, hasUsername, hasPassword)
	}

	publishToken := client.Publish(topic, 0, false, payload)
	if !publishToken.WaitTimeout(5 * time.Second) {
		return mqttError(errors.New("timed out waiting for MQTT publish"), username, password, hasUsername, hasPassword)
	}
	if err := publishToken.Error(); err != nil {
		return mqttError(fmt.Errorf("publish request failed: %w", err), username, password, hasUsername, hasPassword)
	}
	timestamp, _ := numberValue(data[timestampDataKey])
	debug(fmt.Sprintf("mqtt: Publish completed with QoS 0 (broker receipt and subscriber delivery are not confirmed) %s:%s", time.Unix(int64(timestamp), 0).Local().Format("15:04:05"), payload))
	return nil
}

func mqttError(err error, username, password any, hasUsername, hasPassword bool) error {
	message := err.Error()
	for _, entry := range []struct {
		value any
		set   bool
	}{{username, hasUsername}, {password, hasPassword}} {
		if !entry.set || entry.value == nil {
			continue
		}
		secret := stringValue(entry.value, "")
		if secret != "" {
			message = strings.ReplaceAll(message, secret, "[redacted]")
		}
	}
	debug("mqtt: Error publishing: "+message, "ERROR")
	return errors.New(message)
}

func encodeReadingsJSON(data map[string]any) (string, error) {
	parts := make([]string, 0, len(data))
	for _, key := range orderedDataKeys(data) {
		encodedKey, err := json.Marshal(key)
		if err != nil {
			return "", err
		}
		encodedValue, err := encodeJSONValue(data[key])
		if err != nil {
			return "", err
		}
		parts = append(parts, string(encodedKey)+": "+string(encodedValue))
	}
	return "{" + strings.Join(parts, ", ") + "}", nil
}

func encodeJSONValue(value any) ([]byte, error) {
	switch number := value.(type) {
	case float64:
		if math.IsNaN(number) || math.IsInf(number, 0) {
			return nil, fmt.Errorf("cannot JSON encode non-finite value")
		}
		return []byte(formatFloat(number)), nil
	case float32:
		return encodeJSONValue(float64(number))
	default:
		return json.Marshal(value)
	}
}

func formatFloat(value float64) string {
	formatted := strconv.FormatFloat(value, 'g', -1, 64)
	if !strings.ContainsAny(formatted, ".eE") {
		formatted += ".0"
	}
	return formatted
}

func logVictoriaMetrics(config, data map[string]any) {
	baseURL := stringValue(configValue(config, urlConfigKey, "http://victoriametrics:8428"), "http://victoriametrics:8428")
	baseURL = strings.TrimRight(baseURL, "/")
	endpoint, err := url.Parse(baseURL + "/write")
	if err != nil || endpoint.Scheme == "" || endpoint.Host == "" {
		debug(fmt.Sprintf("VictoriaMetrics: Error writing to %s: invalid URL", baseURL), "ERROR")
		return
	}
	line, timestamp, problem := victoriaMetricsLine(config, data)
	if problem != "" {
		debug("VictoriaMetrics: "+problem, "ERROR")
		return
	}
	query := endpoint.Query()
	query.Set("precision", "s")
	endpoint.RawQuery = query.Encode()

	request, err := http.NewRequest(http.MethodPost, endpoint.String(), strings.NewReader(line))
	if err != nil {
		debug(fmt.Sprintf("VictoriaMetrics: Error writing to %s: %s", endpoint.String(), err), "ERROR")
		return
	}
	request.Header.Set("Content-Type", "text/plain")
	user, hasUser := config[userConfigKey]
	password, hasPassword := config[passwordConfigKey]
	if hasUser && hasPassword && user != nil && password != nil {
		request.SetBasicAuth(stringValue(user, ""), stringValue(password, ""))
	}
	timeoutSeconds, ok := numberValue(configValue(config, timeoutConfigKey, 5))
	if !ok {
		timeoutSeconds = 5
	}
	client := &http.Client{Timeout: time.Duration(timeoutSeconds * float64(time.Second))}
	response, err := client.Do(request)
	if err != nil {
		debug(fmt.Sprintf("VictoriaMetrics: Error writing to %s: %s", endpoint.String(), err), "ERROR")
		return
	}
	defer func() {
		if err := response.Body.Close(); err != nil {
			debug(fmt.Sprintf("VictoriaMetrics: Error closing response body from %s: %s", endpoint.String(), err), "ERROR")
		}
	}()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		debug(fmt.Sprintf("VictoriaMetrics: Error writing to %s: HTTP %s", endpoint.String(), response.Status), "ERROR")
		return
	}
	debug(fmt.Sprintf("VictoriaMetrics: Tesla published %d:%s", timestamp, line))
}

func victoriaMetricsLine(config, data map[string]any) (string, int64, string) {
	measurement := escapeLineProtocolKey(stringifyValue(configValue(config, measurementConfigKey, "Tesla")), false)
	job, ok := validVictoriaMetricsLabel(configValue(config, jobConfigKey, "dataload"))
	if !ok {
		return "", 0, "Missing or invalid job label"
	}
	instanceValue := configValue(config, instanceConfigKey, "")
	if _, present := config[instanceConfigKey]; !present {
		instanceValue, _ = os.Hostname()
	}
	instance, ok := validVictoriaMetricsLabel(instanceValue)
	if !ok {
		return "", 0, "Missing or invalid instance label"
	}
	timestamp, ok := victoriaMetricsTimestamp(data)
	if !ok {
		return "", 0, "Missing or invalid reading timestamp"
	}
	fields := victoriaMetricsFields(data)
	if len(fields) == 0 {
		return "", 0, "No numeric fields to publish"
	}
	line := fmt.Sprintf("%s,job=%s,instance=%s %s %d", measurement,
		escapeLineProtocolKey(job, true), escapeLineProtocolKey(instance, true), strings.Join(fields, ","), timestamp)
	return line, timestamp, ""
}

func validVictoriaMetricsLabel(value any) (string, bool) {
	label, ok := value.(string)
	return label, ok && strings.TrimSpace(label) != "" && !strings.ContainsAny(label, "\r\n")
}

func victoriaMetricsTimestamp(data map[string]any) (int64, bool) {
	value, ok := data[timestampDataKey]
	number, numeric := numberValue(value)
	if !ok || !numeric || math.IsNaN(number) || math.IsInf(number, 0) {
		return 0, false
	}
	return int64(number), true
}

func victoriaMetricsFields(data map[string]any) []string {
	fields := make([]string, 0, len(data))
	for _, name := range orderedDataKeys(data) {
		value := data[name]
		if _, isBool := value.(bool); isBool {
			continue
		}
		number, ok := numberValue(value)
		if !ok || math.IsNaN(number) || math.IsInf(number, 0) {
			continue
		}
		encodedValue := formatFloat(number)
		if isIntegral(value) {
			encodedValue = strconv.FormatInt(int64(number), 10) + "i"
		}
		fields = append(fields, escapeLineProtocolKey(name, true)+"="+encodedValue)
	}
	return fields
}

func escapeLineProtocolKey(value string, escapeEquals bool) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, " ", `\ `)
	value = strings.ReplaceAll(value, ",", `\,`)
	if escapeEquals {
		value = strings.ReplaceAll(value, "=", `\=`)
	}
	return value
}

func configValue(config map[string]any, key string, fallback any) any {
	if value, ok := config[key]; ok {
		return value
	}
	return fallback
}

func stringifyValue(value any) string {
	if value == nil {
		return "None"
	}
	return fmt.Sprint(value)
}

func intValue(value any, fallback int) int {
	if number, ok := numberValue(value); ok {
		return int(number)
	}
	return fallback
}

func isIntegral(value any) bool {
	switch value.(type) {
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return true
	default:
		return false
	}
}
