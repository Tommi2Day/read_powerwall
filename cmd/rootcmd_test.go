package cmd

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	log "github.com/sirupsen/logrus"
	"github.com/spf13/pflag"
)

const (
	alternateConfigFile     = "alternate.yml"
	flagConfigFile          = "flag.yml"
	testConfigFlag          = "--config"
	testHelpFlag            = "--help"
	testVersionCommand      = "version"
	loggerStartupChildEnv   = "READ_POWERWALL_TEST_LOGGER_STARTUP_CHILD"
	loggerStartupErrorText  = "startup logger stderr marker"
	invalidNumberValue      = "not-a-number"
	fractionalMQTTPortValue = "1883.5"
	overflowMQTTPortValue   = "9223372036854775808"
	logLevelPanic           = "panic"
	logLevelFatal           = "fatal"
	logLevelError           = "error"
	logLevelWarn            = "warn"
	logLevelInfo            = "info"
	logLevelDebug           = "debug"
	logLevelTrace           = "trace"
)

func TestLoadAppConfigExplicitAndOverrides(t *testing.T) {
	path := filepath.Join(t.TempDir(), "powerwall.yml")
	contents := "tesla:\n  gwhost: yaml-gateway\nRefresh: 15\nlog_level: warn\n" +
		"mqtt:\n  mqttport: 1883\nvictoriametrics: null\n"
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("READ_POWERWALL_TESLA_GWHOST", "environment-gateway")
	t.Setenv("READ_POWERWALL_REFRESH", "4.5")
	t.Setenv("READ_POWERWALL_LOG_LEVEL", "info")
	t.Setenv("READ_POWERWALL_MQTT_MQTTPORT", "2883")
	flags := pflag.NewFlagSet("test", pflag.ContinueOnError)
	flags.String("log-level", "", "")
	if err := flags.Set("log-level", " DeBuG "); err != nil {
		t.Fatal(err)
	}

	config, err := loadAppConfig(path, flags)
	if err != nil {
		t.Fatal(err)
	}
	tesla, ok := asMap(config["tesla"])
	if !ok || tesla["gwhost"] != "environment-gateway" {
		t.Fatalf("tesla config = %v", config["tesla"])
	}
	if refresh, ok := numberValue(config[configRefreshKey]); !ok || refresh != 4.5 {
		t.Errorf("refresh = %v, want 4.5", config[configRefreshKey])
	}
	if config[configLogLevelKey] != " DeBuG " {
		t.Errorf("log level = %v, want flag value", config[configLogLevelKey])
	}
	mqtt, ok := asMap(config["mqtt"])
	if !ok {
		t.Fatalf("mqtt config = %v", config["mqtt"])
	}
	if port, ok := numberValue(mqtt["mqttport"]); !ok || port != 2883 {
		t.Errorf("mqtt port = %v, want 2883", mqtt["mqttport"])
	}
	if value, exists := config["victoriametrics"]; exists && value != nil {
		t.Errorf("null VictoriaMetrics section = %#v, want disabled output", value)
	}
}

func TestLoadAppConfigLogLevelEnvironmentOverridesFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "powerwall.yml")
	if err := os.WriteFile(path, []byte("log_level: warn\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("READ_POWERWALL_LOG_LEVEL", " INFO ")
	config, err := loadAppConfig(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := config[configLogLevelKey]; got != " INFO " {
		t.Errorf("log level = %v, want environment value", got)
	}
}

func TestLoadAppConfigSearchAndErrors(t *testing.T) {
	oldWorkingDirectory, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	workingDirectory := t.TempDir()
	if err := os.Chdir(workingDirectory); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(oldWorkingDirectory); err != nil {
			t.Errorf("restore working directory: %v", err)
		}
	})
	if err := os.WriteFile(defaultConfigPath(), []byte("tesla: {}\nRefresh: 0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadAppConfig("", nil); err != nil {
		t.Fatalf("search current directory: %v", err)
	}
	if _, err := loadAppConfig(filepath.Join(workingDirectory, "missing.yml"), nil); err == nil {
		t.Error("expected explicit missing config error")
	}
	badPath := filepath.Join(workingDirectory, "invalid.yml")
	if err := os.WriteFile(badPath, []byte("tesla: [\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadAppConfig(badPath, nil); err == nil {
		t.Error("expected malformed config error")
	}
}

func TestLogLevelShorthandFlags(t *testing.T) {
	path := filepath.Join(t.TempDir(), "powerwall.yml")
	if err := os.WriteFile(path, []byte("log_level: warn\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("READ_POWERWALL_LOG_LEVEL", "error")
	for _, level := range []string{logLevelDebug, logLevelInfo} {
		command := newRootCmd()
		if err := command.ParseFlags([]string{"--" + level}); err != nil {
			t.Fatal(err)
		}
		config, err := loadAppConfig(path, command.Flags())
		if err != nil {
			t.Fatal(err)
		}
		if got := config[configLogLevelKey]; got != level {
			t.Errorf("--%s: log level = %v", level, got)
		}
	}

	debugArg := "--" + logLevelDebugFlag
	for _, args := range [][]string{{debugArg, "--" + logLevelInfoFlag}, {debugArg, "--log-level", "warn"}} {
		command := newRootCmd()
		command.SetArgs(append(args, "--config", path))
		command.SetOut(io.Discard)
		command.SetErr(io.Discard)
		if err := command.Execute(); err == nil || !strings.Contains(err.Error(), "none of the others can be") {
			t.Errorf("%v: error = %v, want mutually exclusive flags error", args, err)
		}
	}
}

func TestLogReadings(t *testing.T) {
	var output bytes.Buffer
	previousOutput, previousLevel := log.StandardLogger().Out, log.GetLevel()
	previousLocal := time.Local
	time.Local = time.FixedZone("test-local", -5*60*60)
	t.Cleanup(func() {
		log.SetOutput(previousOutput)
		log.SetLevel(previousLevel)
		time.Local = previousLocal
	})
	log.SetOutput(&output)
	log.SetLevel(log.InfoLevel)

	data := map[string]any{solarReadingKey: 1686.0, timestampDataKey: int64(1700000000), loadReadingKey: 1104.5}
	logReadings(data)

	want := "Readings: timestamp=2023-11-14T17:13:20-05:00 load=1104.5 solar=1686"
	if got := output.String(); !strings.Contains(got, "info") && !strings.Contains(got, "INFO") || !strings.Contains(got, want) {
		t.Errorf("log output = %q, want info line %q", got, want)
	}
	if got := data[timestampDataKey]; got != int64(1700000000) {
		t.Errorf("input timestamp = %#v, want unchanged Unix timestamp", got)
	}

	output.Reset()
	logReadings(map[string]any{timestampDataKey: "not-a-number"})
	if got := output.String(); !strings.Contains(got, "timestamp=not-a-number") {
		t.Errorf("nonnumeric timestamp output = %q, want original value", got)
	}
}

func TestConfigSearchOrder(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	want := []string{filepath.Join(string(filepath.Separator), "etc", "read_powerwall"), filepath.Join(home, "etc"), filepath.Join(home, ".read_powerwall"), "."}
	if got := configSearchPaths(); !slices.Equal(got, want) {
		t.Fatalf("search paths = %v, want %v", got, want)
	}
	if _, err := os.Stat(filepath.Join(want[0], defaultConfigPath())); err == nil {
		t.Skip("system config file would take precedence")
	}

	t.Chdir(t.TempDir())
	// Add files from lowest to highest priority; each new one must win.
	for value, dir := range []string{".", want[2], want[1]} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		contents := []byte("Refresh: " + strconv.Itoa(value) + "\n")
		if err := os.WriteFile(filepath.Join(dir, defaultConfigPath()), contents, 0600); err != nil {
			t.Fatal(err)
		}
		config, err := loadAppConfig("", nil)
		if err != nil {
			t.Fatal(err)
		}
		if refresh, ok := numberValue(config[configRefreshKey]); !ok || refresh != float64(value) {
			t.Errorf("refresh = %v, want value from %s", config[configRefreshKey], dir)
		}
	}
}

func TestConfigPathFromArgs(t *testing.T) {
	for _, tc := range []struct {
		name     string
		flagPath string
		args     []string
		want     string
		wantErr  bool
	}{
		{name: "default search", want: ""},
		{name: "positional path", args: []string{alternateConfigFile}, want: alternateConfigFile},
		{name: "flag takes precedence", flagPath: flagConfigFile, args: []string{"argument.yml"}, want: flagConfigFile},
		{name: "too many positional paths", args: []string{"one.yml", "two.yml"}, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := configPathFromArgs(tc.flagPath, tc.args)
			if (err != nil) != tc.wantErr || got != tc.want {
				t.Fatalf("configPathFromArgs() = %q, %v; want %q, error=%t", got, err, tc.want, tc.wantErr)
			}
		})
	}
}

func TestCoerceConfigValueUsesCommonConverters(t *testing.T) {
	for _, tc := range []struct {
		name  string
		key   string
		value string
		want  any
	}{
		{name: "refresh float", key: configRefreshKey, value: "4.5", want: 4.5},
		{name: "timeout float", key: "victoriametrics.timeout", value: "2.25", want: 2.25},
		{name: "mqtt port", key: configMQTTPortPath, value: "1883", want: 1883},
		{name: "invalid float", key: configRefreshKey, value: invalidNumberValue, want: invalidNumberValue},
		{name: "invalid integer", key: configMQTTPortPath, value: fractionalMQTTPortValue, want: fractionalMQTTPortValue},
		{name: "int64 overflow", key: configMQTTPortPath, value: overflowMQTTPortValue, want: overflowMQTTPortValue},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := coerceConfigValue(tc.key, tc.value); got != tc.want {
				t.Errorf("coerceConfigValue(%q, %q) = %#v, want %#v", tc.key, tc.value, got, tc.want)
			}
		})
	}
	if strconv.IntSize == 32 {
		if got := coerceConfigValue(configMQTTPortPath, "2147483648"); got != "2147483648" {
			t.Errorf("32-bit mqtt port overflow = %#v, want original string", got)
		}
	}
}

func TestRootCommandHelpAndMissingConfig(t *testing.T) {
	t.Run("help does not need config", func(t *testing.T) {
		command := newRootCmd()
		var stdout, stderr bytes.Buffer
		command.SetOut(&stdout)
		command.SetErr(&stderr)
		command.SetArgs([]string{testHelpFlag})
		if err := command.Execute(); err != nil {
			t.Fatalf("help: %v", err)
		}
		if !strings.Contains(stdout.String(), "Usage:") || !strings.Contains(stdout.String(), testConfigFlag) || !strings.Contains(stdout.String(), "--log-level") {
			t.Errorf("help output = %q", stdout.String())
		}
	})

	t.Run("missing explicit config fails", func(t *testing.T) {
		command := newRootCmd()
		command.SetArgs([]string{testConfigFlag, filepath.Join(t.TempDir(), "missing.yml")})
		err := command.Execute()
		if err == nil || !strings.Contains(err.Error(), "cannot read config file") {
			t.Errorf("missing config error = %v", err)
		}
	})
}

func TestLoggerDefaultsToStderrForStartupErrors(t *testing.T) {
	if os.Getenv(loggerStartupChildEnv) == "1" {
		logger := log.StandardLogger()
		if logger.Out != os.Stderr {
			t.Errorf("logger output = %T, want os.Stderr", logger.Out)
		}
		if logger.GetLevel() != log.ErrorLevel {
			t.Errorf("logger level = %s, want error", logger.GetLevel())
		}
		log.Error(loggerStartupErrorText)
		return
	}

	executable, err := os.Executable()
	if err != nil {
		t.Fatalf("locate test executable: %v", err)
	}
	command := exec.Command(executable, "-test.run=^TestLoggerDefaultsToStderrForStartupErrors$")
	command.Env = append(os.Environ(), loggerStartupChildEnv+"=1")
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	if err := command.Run(); err != nil {
		t.Fatalf("startup logger subprocess: %v\nstdout: %s\nstderr: %s", err, stdout.String(), stderr.String())
	}
	if strings.Contains(stdout.String(), loggerStartupErrorText) {
		t.Errorf("startup error was written to stdout: %s", stdout.String())
	}
	if !strings.Contains(stderr.String(), loggerStartupErrorText) {
		t.Errorf("startup error was not written to stderr: %s", stderr.String())
	}
}

func TestConfigureLogger(t *testing.T) {
	logger := log.StandardLogger()
	oldOutput, oldFormatter, oldLevel, oldReportCaller := logger.Out, logger.Formatter, logger.GetLevel(), logger.ReportCaller
	t.Cleanup(func() {
		logger.SetOutput(oldOutput)
		logger.SetFormatter(oldFormatter)
		logger.SetLevel(oldLevel)
		logger.SetReportCaller(oldReportCaller)
	})

	var output bytes.Buffer
	if err := configureLogger(" DeBuG ", &output); err != nil {
		t.Fatal(err)
	}
	debug("debug message")
	if logger.GetLevel() != log.DebugLevel || !logger.ReportCaller || !strings.Contains(output.String(), "debug message") {
		t.Errorf("debug logger state/output = %s, caller=%t, output=%q", logger.GetLevel(), logger.ReportCaller, output.String())
	}

	output.Reset()
	if err := configureLogger("error", &output); err != nil {
		t.Fatal(err)
	}
	debug("hidden message")
	if logger.GetLevel() != log.ErrorLevel || logger.ReportCaller || output.Len() != 0 {
		t.Errorf("default logger state/output = %s, caller=%t, output=%q", logger.GetLevel(), logger.ReportCaller, output.String())
	}
}

func TestConfigureLoggerLevelsAndInvalidValues(t *testing.T) {
	logger := log.StandardLogger()
	oldOutput, oldFormatter, oldLevel, oldReportCaller := logger.Out, logger.Formatter, logger.GetLevel(), logger.ReportCaller
	t.Cleanup(func() {
		logger.SetOutput(oldOutput)
		logger.SetFormatter(oldFormatter)
		logger.SetLevel(oldLevel)
		logger.SetReportCaller(oldReportCaller)
	})

	for _, test := range []struct {
		name        string
		value       any
		want        log.Level
		wantCaller  bool
		wantInvalid bool
	}{
		{name: logLevelPanic, value: logLevelPanic, want: log.PanicLevel},
		{name: logLevelFatal, value: logLevelFatal, want: log.FatalLevel},
		{name: logLevelError, value: logLevelError, want: log.ErrorLevel},
		{name: logLevelWarn, value: logLevelWarn, want: log.WarnLevel},
		{name: logLevelInfo, value: logLevelInfo, want: log.InfoLevel},
		{name: logLevelDebug, value: logLevelDebug, want: log.DebugLevel, wantCaller: true},
		{name: logLevelTrace, value: logLevelTrace, want: log.TraceLevel, wantCaller: true},
		{name: "invalid name", value: "verbose", wantInvalid: true},
		{name: "non-string", value: 3, wantInvalid: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := configureLogger(test.value, io.Discard)
			if test.wantInvalid {
				if err == nil {
					t.Fatalf("configureLogger(%v) unexpectedly succeeded", test.value)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if logger.GetLevel() != test.want || logger.ReportCaller != test.wantCaller {
				t.Errorf("logger level/caller = %s/%t, want %s/%t", logger.GetLevel(), logger.ReportCaller, test.want, test.wantCaller)
			}
		})
	}
}

func TestInvalidConfiguredLogLevelFailsBeforePolling(t *testing.T) {
	for _, contents := range []string{"log_level: verbose\n", "log_level: 3\n", "log_level: null\n", "log_level: \"\"\n"} {
		t.Run(strings.TrimSpace(contents), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "powerwall.yml")
			if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
				t.Fatal(err)
			}
			command := newRootCmd()
			command.SetArgs([]string{testConfigFlag, path})
			if err := command.Execute(); err == nil || !strings.Contains(err.Error(), "log_level") {
				t.Fatalf("invalid log level error = %v", err)
			}
		})
	}
}

func TestRootCommandDefaultsLogLevelToError(t *testing.T) {
	logger := log.StandardLogger()
	oldOutput, oldFormatter, oldLevel, oldReportCaller := logger.Out, logger.Formatter, logger.GetLevel(), logger.ReportCaller
	t.Cleanup(func() {
		logger.SetOutput(oldOutput)
		logger.SetFormatter(oldFormatter)
		logger.SetLevel(oldLevel)
		logger.SetReportCaller(oldReportCaller)
	})

	path := filepath.Join(t.TempDir(), "powerwall.yml")
	if err := os.WriteFile(path, []byte("Refresh: 1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	command := newRootCmd()
	command.SetArgs([]string{testConfigFlag, path})
	var stderr bytes.Buffer
	command.SetErr(&stderr)
	err := command.Execute()
	if err == nil || !strings.Contains(err.Error(), "missing or invalid tesla section") {
		t.Fatalf("expected validation failure after logger setup, got %v", err)
	}
	if logger.GetLevel() != log.ErrorLevel {
		t.Errorf("default log level = %s, want error", logger.GetLevel())
	}
}
