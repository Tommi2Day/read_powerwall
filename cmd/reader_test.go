package cmd

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestPublishOutputs(t *testing.T) {
	mqttConfig := map[string]any{mqttHostConfigKey: defaultMQTTHost}
	vmConfig := map[string]any{urlConfigKey: "http://victoriametrics:8428"}
	data := map[string]any{timestampDataKey: int64(1700000000), loadReadingKey: 10.0}
	var calls []string
	writers := outputWriters{
		mqtt: func(config, reading map[string]any) error {
			calls = append(calls, mqttSectionKey)
			if !reflect.DeepEqual(config, mqttConfig) || !reflect.DeepEqual(reading, data) {
				t.Errorf("unexpected MQTT input: %v %v", config, reading)
			}
			return nil
		},
		victoriaMetrics: func(config, reading map[string]any) error {
			calls = append(calls, victoriaMetricsSectionKey)
			if !reflect.DeepEqual(config, vmConfig) || !reflect.DeepEqual(reading, data) {
				t.Errorf("unexpected VictoriaMetrics input: %v %v", config, reading)
			}
			return nil
		},
	}
	for _, config := range []map[string]any{{}, {mqttSectionKey: nil, victoriaMetricsSectionKey: nil}} {
		if err := publishOutputs(config, data, writers); err != nil || len(calls) != 0 {
			t.Fatalf("optional outputs: calls=%v, error=%v", calls, err)
		}
	}
	if err := publishOutputs(map[string]any{mqttSectionKey: mqttConfig, victoriaMetricsSectionKey: vmConfig}, data, writers); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(calls, []string{mqttSectionKey, victoriaMetricsSectionKey}) {
		t.Errorf("calls = %v", calls)
	}
	writers.mqtt = func(_, _ map[string]any) error { return errors.New("MQTT failed") }
	calls = nil
	if err := publishOutputs(map[string]any{mqttSectionKey: mqttConfig, victoriaMetricsSectionKey: vmConfig}, data, writers); err == nil || len(calls) != 0 {
		t.Errorf("MQTT failure should stop processing: calls=%v, error=%v", calls, err)
	}
}

type testReader struct {
	closed bool
	read   int
}

func (reader *testReader) getData(_ context.Context, _ map[string]any) (map[string]any, error) {
	reader.read++
	return map[string]any{timestampDataKey: int64(1)}, nil
}

func (reader *testReader) close() {
	reader.closed = true
}

func TestRunPollingStopsAndCloses(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reader := &testReader{}
	writers := outputWriters{mqtt: func(_, _ map[string]any) error {
		cancel()
		return nil
	}}
	if err := runPolling(ctx, time.Hour, nil, map[string]any{mqttSectionKey: map[string]any{}}, reader, writers); err != nil {
		t.Fatal(err)
	}
	if !reader.closed || reader.read != 1 {
		t.Errorf("reader state = %+v", reader)
	}
}

type canceledReader struct {
	cancel context.CancelFunc
	closed bool
}

func (reader *canceledReader) getData(ctx context.Context, _ map[string]any) (map[string]any, error) {
	reader.cancel()
	return nil, ctx.Err()
}

func (reader *canceledReader) close() {
	reader.closed = true
}

func TestRunPollingInterruptedDuringRead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reader := &canceledReader{cancel: cancel}
	if err := runPolling(ctx, time.Hour, nil, nil, reader, outputWriters{}); err != nil {
		t.Fatalf("interrupted polling returned error: %v", err)
	}
	if !reader.closed {
		t.Error("gateway was not closed")
	}
}
