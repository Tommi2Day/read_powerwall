package cmd

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	log "github.com/sirupsen/logrus"
)

type powerwallReader interface {
	getData(context.Context, map[string]any) (map[string]any, error)
	close()
}

type outputWriters struct {
	mqtt            func(map[string]any, map[string]any) error
	victoriaMetrics func(map[string]any, map[string]any) error
}

func defaultConfigPath() string {
	return "read_powerwall.yml"
}

func debug(message any, level ...string) {
	severity := "DEBUG"
	if len(level) > 0 && level[0] != "" {
		severity = strings.ToUpper(level[0])
	}
	switch severity {
	case "ERROR":
		log.Error(message)
	case "WARN", "WARNING":
		log.Warn(message)
	case "INFO":
		log.Info(message)
	case "TRACE":
		log.Trace(message)
	default:
		log.Debug(message)
	}
}

func runWithConfig(ctx context.Context, config map[string]any) error {
	teslaConfig, ok := asMap(config[teslaConfigSectionKey])
	if !ok {
		return errors.New("config error: missing or invalid tesla section")
	}
	refreshValue, hasRefresh := configValueCaseInsensitive(config, configRefreshKey)
	refreshSeconds, ok := numberValue(refreshValue)
	if !hasRefresh || !ok {
		return errors.New("config error: missing or invalid Refresh value")
	}
	if refreshSeconds < 0 {
		return errors.New("config error: Refresh cannot be negative")
	}

	gatewayHost := stringValue(teslaConfig["gwhost"], "tesla")
	gateway, err := newPowerwallClient(gatewayHost)
	if err != nil {
		return err
	}
	return runPolling(ctx, time.Duration(refreshSeconds*float64(time.Second)), teslaConfig, config, gateway, defaultOutputWriters())
}

func configValueCaseInsensitive(config map[string]any, key string) (any, bool) {
	for name, value := range config {
		if strings.EqualFold(name, key) {
			return value, true
		}
	}
	return nil, false
}

func defaultOutputWriters() outputWriters {
	return outputWriters{
		mqtt: logMQTT,
		victoriaMetrics: func(config, data map[string]any) error {
			logVictoriaMetrics(config, data)
			return nil
		},
	}
}

func runPolling(ctx context.Context, refresh time.Duration, teslaConfig, config map[string]any, gateway powerwallReader, writers outputWriters) error {
	defer gateway.close()
	for {
		data, err := gateway.getData(ctx, teslaConfig)
		if err != nil {
			if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
				return nil
			}
			return err
		}
		if err := publishOutputs(config, data, writers); err != nil {
			return err
		}
		timer := time.NewTimer(refresh)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return nil
		case <-timer.C:
		}
	}
}

func publishOutputs(config, data map[string]any, writers outputWriters) error {
	if mqttConfig, ok := asMap(config[mqttSectionKey]); ok && writers.mqtt != nil {
		if err := writers.mqtt(mqttConfig, data); err != nil {
			return err
		}
	}
	if victoriaConfig, ok := asMap(config[victoriaMetricsSectionKey]); ok && writers.victoriaMetrics != nil {
		if err := writers.victoriaMetrics(victoriaConfig, data); err != nil {
			return err
		}
	}
	return nil
}

func asMap(value any) (map[string]any, bool) {
	result, ok := value.(map[string]any)
	return result, ok
}

func stringValue(value any, fallback string) string {
	if value == nil {
		return fallback
	}
	if result, ok := value.(string); ok {
		return result
	}
	return fmt.Sprint(value)
}

func numberValue(value any) (float64, bool) {
	switch number := value.(type) {
	case int:
		return float64(number), true
	case int8:
		return float64(number), true
	case int16:
		return float64(number), true
	case int32:
		return float64(number), true
	case int64:
		return float64(number), true
	case uint:
		return float64(number), true
	case uint8:
		return float64(number), true
	case uint16:
		return float64(number), true
	case uint32:
		return float64(number), true
	case uint64:
		return float64(number), true
	case float32:
		return float64(number), true
	case float64:
		return number, true
	default:
		return 0, false
	}
}

func orderedDataKeys(data map[string]any) []string {
	preferred := []string{timestampDataKey, loadReadingKey, batteryReadingKey, siteReadingKey, solarReadingKey, percentageReadingKey}
	keys := make([]string, 0, len(data))
	included := make(map[string]bool, len(data))
	for _, key := range preferred {
		if _, ok := data[key]; ok {
			keys = append(keys, key)
			included[key] = true
		}
	}
	other := make([]string, 0, len(data)-len(keys))
	for key := range data {
		if !included[key] {
			other = append(other, key)
		}
	}
	sort.Strings(other)
	return append(keys, other...)
}
