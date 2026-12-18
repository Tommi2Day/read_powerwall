package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tommi2day/gomodules/common"
	"go.yaml.in/yaml/v3"
)

const dockerTestMeasurement = "Tesla"
const dockerTestJob = "read_powerwall_test"

func TestMQTTDocker(t *testing.T) {
	if os.Getenv("SKIP_MQTT") != "" {
		t.Skip("Skipping MQTT testing in CI environment")
	}
	mqttContainer, err := prepareMqttContainer()
	defer common.DestroyDockerContainer(mqttContainer)
	if err != nil || mqttContainer == nil {
		t.Fatalf("MQTT server not available: %v", err)
	}

	testID := dockerTestID()
	config := writeDockerTestConfig(t, "https://127.0.0.1:1", testID, true, false)
	mqttConfig, _ := asMap(config[mqttSectionKey])
	received := subscribeMqttTest(t, stringValue(mqttConfig[mqttTopicConfigKey], ""))

	readings := dockerTestReadings()
	if err = logMQTT(mqttConfig, readings); err != nil {
		t.Fatalf("logMQTT failed: %v", err)
	}
	assertMqttTestPayload(t, waitForMqttTestMessage(t, received), readings)
}

func TestVictoriaMetricsDocker(t *testing.T) {
	if os.Getenv("SKIP_VM") != "" {
		t.Skip("Skipping VictoriaMetrics testing in CI environment")
	}
	vmContainer, err := prepareVictoriaMetricsContainer()
	defer common.DestroyDockerContainer(vmContainer)
	if err != nil || vmContainer == nil {
		t.Fatalf("VictoriaMetrics server not available: %v", err)
	}

	testID := dockerTestID()
	config := writeDockerTestConfig(t, "https://127.0.0.1:1", testID, false, true)
	vmConfig, _ := asMap(config[victoriaMetricsSectionKey])

	readings := dockerTestReadings()
	logVictoriaMetrics(vmConfig, readings)
	assertVictoriaMetricsTestValues(t, testID, readings)
}

func TestPipelineDocker(t *testing.T) {
	if os.Getenv("SKIP_MQTT") != "" || os.Getenv("SKIP_VM") != "" {
		t.Skip("Skipping pipeline testing in CI environment")
	}
	mqttContainer, err := prepareMqttContainer()
	defer common.DestroyDockerContainer(mqttContainer)
	if err != nil || mqttContainer == nil {
		t.Fatalf("MQTT server not available: %v", err)
	}
	vmContainer, err := prepareVictoriaMetricsContainer()
	defer common.DestroyDockerContainer(vmContainer)
	if err != nil || vmContainer == nil {
		t.Fatalf("VictoriaMetrics server not available: %v", err)
	}

	gatewayServer, gateway := startPowerwallTestGateway(t)
	testID := dockerTestID()
	config := writeDockerTestConfig(t, gatewayServer.URL, testID, true, true)
	mqttConfig, _ := asMap(config[mqttSectionKey])
	received := subscribeMqttTest(t, stringValue(mqttConfig[mqttTopicConfigKey], ""))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	command := newRootCmd()
	command.SetContext(ctx)
	command.SetArgs([]string{testConfigFlag, config[dockerTestConfigPathKey].(string)})
	command.SetOut(io.Discard)
	command.SetErr(io.Discard)
	done := make(chan error, 1)
	go func() { done <- command.Execute() }()

	expected := map[string]any{
		loadReadingKey:       123.46,
		batteryReadingKey:    -4.13,
		siteReadingKey:       0.0,
		solarReadingKey:      0.0,
		percentageReadingKey: 87.6,
	}
	assertMqttTestPayload(t, waitForMqttTestMessage(t, received), expected)
	assertVictoriaMetricsTestValues(t, testID, expected)

	cancel()
	select {
	case err = <-done:
		if err != nil {
			t.Fatalf("application command failed: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("application command did not stop after cancellation")
	}

	wantRequests := []string{
		"POST " + powerwallLoginPath,
		"GET " + powerwallStatusPath,
		"GET " + powerwallMetersPath,
		"GET " + powerwallStateOfEnergyPath,
	}
	if !reflect.DeepEqual(gateway.requests, wantRequests) {
		t.Errorf("mock Powerwall requests = %v, want %v", gateway.requests, wantRequests)
	}
}

// dockerTestConfigPathKey is an extra key added to the returned config holding the generated file path
const dockerTestConfigPathKey = "__config_path"

func dockerTestID() string {
	return strconv.FormatInt(time.Now().UnixNano(), 10)
}

// writeDockerTestConfig writes a config file pointing to the test containers and loads it like the application does
func writeDockerTestConfig(t *testing.T, gatewayURL, testID string, withMqtt, withVM bool) map[string]any {
	t.Helper()
	fileConfig := map[string]any{
		teslaConfigSectionKey: map[string]any{
			powerwallHostConfigKey:     gatewayURL,
			powerwallEmailConfigKey:    powerwallTestEmail,
			powerwallPasswordConfigKey: powerwallTestPassword,
		},
		configRefreshKey:  3600,
		configLogLevelKey: "error",
	}
	if withMqtt {
		fileConfig[mqttSectionKey] = map[string]any{
			mqttHostConfigKey:  mqttHost,
			mqttPortConfigKey:  mqttPort,
			mqttTopicConfigKey: "read_powerwall/test/" + testID,
		}
	}
	if withVM {
		fileConfig[victoriaMetricsSectionKey] = map[string]any{
			urlConfigKey:         vmAddress,
			measurementConfigKey: dockerTestMeasurement,
			jobConfigKey:         dockerTestJob,
			instanceConfigKey:    "read_powerwall-" + testID,
			timeoutConfigKey:     5,
		}
	}
	contents, err := yaml.Marshal(fileConfig)
	if err != nil {
		t.Fatalf("marshal test config: %v", err)
	}
	configPath := filepath.Join(t.TempDir(), "read_powerwall.yml")
	if err = os.WriteFile(configPath, contents, 0600); err != nil {
		t.Fatalf("write test config: %v", err)
	}
	// make sure environment overrides do not redirect the test outputs
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(strings.ToUpper(name), configEnvPrefix+"_") {
			t.Setenv(name, "")
		}
	}
	config, err := loadAppConfig(configPath, nil)
	if err != nil {
		t.Fatalf("load test config: %v", err)
	}
	config[dockerTestConfigPathKey] = configPath
	return config
}

func dockerTestReadings() map[string]any {
	return map[string]any{
		timestampDataKey:     time.Now().Unix(),
		loadReadingKey:       123.5,
		batteryReadingKey:    -15.25,
		siteReadingKey:       44.75,
		solarReadingKey:      78.125,
		percentageReadingKey: 82,
	}
}

func assertMqttTestPayload(t *testing.T, payload []byte, readings map[string]any) {
	t.Helper()
	var actual map[string]any
	if err := json.Unmarshal(payload, &actual); err != nil {
		t.Fatalf("decode MQTT payload %q: %v", payload, err)
	}
	for key, want := range readings {
		got, gotOK := numberValue(actual[key])
		wantNumber, _ := numberValue(want)
		if !gotOK || got != wantNumber {
			t.Errorf("MQTT reading %s = %v, want %v", key, actual[key], want)
		}
	}
}

func assertVictoriaMetricsTestValues(t *testing.T, testID string, readings map[string]any) {
	t.Helper()
	loadName := dockerTestMeasurement + "_" + loadReadingKey
	percentageName := dockerTestMeasurement + "_" + percentageReadingKey
	query := fmt.Sprintf("{job=%q,instance=%q}", dockerTestJob, "read_powerwall-"+testID)
	metrics, err := waitForVictoriaMetricsSeries(query, loadName, percentageName)
	if err != nil {
		t.Fatalf("VictoriaMetrics did not return test series: %v", err)
	}
	for name, key := range map[string]string{loadName: loadReadingKey, percentageName: percentageReadingKey} {
		want, _ := numberValue(readings[key])
		if metrics[name] != want {
			t.Errorf("VictoriaMetrics %s = %v, want %v", name, metrics[name], want)
		}
	}
}
