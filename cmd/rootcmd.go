package cmd

import (
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	log "github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"
	"github.com/tommi2day/gomodules/common"
	prefixed "github.com/x-cray/logrus-prefixed-formatter"
	"go.yaml.in/yaml/v3"
)

const (
	configEnvPrefix            = "READ_POWERWALL"
	configName                 = "read_powerwall"
	configType                 = "yaml"
	configLogLevelKey          = "log_level"
	configRefreshKey           = "refresh"
	configMQTTPortPath         = "mqtt.mqttport"
	configMQTTPortKey          = mqttPortConfigKey
	victoriaMetricsTimeoutPath = "victoriametrics.timeout"
	teslaConfigSectionKey      = "tesla"
	logLevelDebugFlag          = "debug"
	logLevelInfoFlag           = "info"
)

var RootCmd = newRootCmd()

func init() {
	log.SetOutput(os.Stderr)
	log.SetLevel(log.ErrorLevel)
}

func Execute() error {
	return RootCmd.Execute()
}

func newRootCmd() *cobra.Command {
	command := &cobra.Command{
		Use:           "read_powerwall [config-file]",
		Short:         "Poll a Tesla Powerwall gateway and publish readings",
		Long:          "Read Powerwall gateway measurements and optionally publish them to MQTT and VictoriaMetrics.",
		SilenceErrors: true,
		SilenceUsage:  true,
		Args:          cobra.MaximumNArgs(1),
	}
	command.PersistentFlags().StringP("config", "C", "", "config file name")
	command.PersistentFlags().String("log-level", "", "logging level (panic, fatal, error, warn, info, debug, trace)")
	command.PersistentFlags().Bool(logLevelDebugFlag, false, "shorthand for --log-level debug")
	command.PersistentFlags().Bool(logLevelInfoFlag, false, "shorthand for --log-level info")
	command.MarkFlagsMutuallyExclusive("log-level", logLevelDebugFlag, logLevelInfoFlag)
	command.AddCommand(newVersionCmd())
	command.RunE = func(command *cobra.Command, args []string) error {
		configPath, err := command.Flags().GetString("config")
		if err != nil {
			return err
		}
		configPath, err = configPathFromArgs(configPath, args)
		if err != nil {
			return err
		}
		config, err := loadAppConfig(configPath, command.Flags())
		if err != nil {
			return err
		}
		if err := configureLogger(configValueDefault(config, configLogLevelKey, "error"), command.ErrOrStderr()); err != nil {
			return err
		}
		ctx, stop := signal.NotifyContext(command.Context(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return runWithConfig(ctx, config)
	}
	return command
}

func configPathFromArgs(flagPath string, args []string) (string, error) {
	if flagPath != "" || len(args) == 0 {
		return flagPath, nil
	}
	if len(args) > 1 {
		return "", fmt.Errorf("expected at most one config file argument")
	}
	return args[0], nil
}

func loadAppConfig(configPath string, flags *pflag.FlagSet) (map[string]any, error) {
	config := viper.New()
	config.SetConfigType(configType)
	config.SetConfigName(configName)
	if configPath != "" {
		config.SetConfigFile(configPath)
	} else {
		for _, path := range configSearchPaths() {
			config.AddConfigPath(path)
		}
	}
	config.SetEnvPrefix(configEnvPrefix)
	config.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	config.AutomaticEnv()
	for _, key := range []string{
		configRefreshKey, configLogLevelKey,
		"tesla.gwhost", "tesla.gwemail", "tesla.gwpass",
		"mqtt.mqtthost", configMQTTPortPath, "mqtt.mqtttopic", "mqtt.mqttuser", "mqtt.mqttpass",
		"victoriametrics.url", "victoriametrics.measurement", "victoriametrics.job", "victoriametrics.instance",
		victoriaMetricsTimeoutPath, "victoriametrics.user", "victoriametrics.password",
	} {
		if err := config.BindEnv(key); err != nil {
			return nil, fmt.Errorf("bind environment variable for %s: %w", key, err)
		}
	}
	if err := bindConfigFlags(config, flags); err != nil {
		return nil, err
	}
	if err := config.ReadInConfig(); err != nil {
		return nil, fmt.Errorf("cannot read config file %s: %w", configPathOrDefault(configPath), err)
	}
	configFile, err := os.ReadFile(config.ConfigFileUsed())
	if err != nil {
		return nil, fmt.Errorf("read config file %s: %w", config.ConfigFileUsed(), err)
	}
	var fileSettings map[string]any
	if err := yaml.Unmarshal(configFile, &fileSettings); err != nil {
		return nil, fmt.Errorf("decode config file %s: %w", config.ConfigFileUsed(), err)
	}
	return configMap(config, fileSettings), nil
}

// configSearchPaths lists the default config directories, highest priority first.
func configSearchPaths() []string {
	paths := []string{filepath.Join(string(filepath.Separator), "etc", "read_powerwall")}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		paths = append(paths, filepath.Join(home, "etc"), filepath.Join(home, ".read_powerwall"))
	}
	return append(paths, ".")
}

func bindConfigFlags(config *viper.Viper, flags *pflag.FlagSet) error {
	if flags == nil {
		return nil
	}
	if err := config.BindPFlags(flags); err != nil {
		return fmt.Errorf("bind command flags: %w", err)
	}
	if flag := flags.Lookup("log-level"); flag != nil {
		if err := config.BindPFlag(configLogLevelKey, flag); err != nil {
			return fmt.Errorf("bind log level flag: %w", err)
		}
	}
	for _, name := range []string{logLevelDebugFlag, logLevelInfoFlag} {
		if enabled, err := flags.GetBool(name); err == nil && enabled {
			config.Set(configLogLevelKey, name)
		}
	}
	return nil
}

func configMap(config *viper.Viper, fileSettings map[string]any) map[string]any {
	result := configRootValues(config, fileSettings)
	sections := map[string][]string{
		teslaConfigSectionKey:     {"gwhost", "gwemail", "gwpass"},
		mqttSectionKey:            {"mqtthost", configMQTTPortKey, "mqtttopic", "mqttuser", "mqttpass"},
		victoriaMetricsSectionKey: {urlConfigKey, "measurement", "job", "instance", "timeout", "user", passwordConfigKey},
	}
	for section, keys := range sections {
		values, present := configSectionValues(config, section, keys)
		if present {
			result[section] = values
		}
	}
	return result
}

func configRootValues(config *viper.Viper, fileSettings map[string]any) map[string]any {
	result := map[string]any{}
	for _, key := range []string{configRefreshKey, configLogLevelKey} {
		if config.IsSet(key) || (key == configLogLevelKey && hasConfigKey(fileSettings, key)) {
			result[key] = coerceConfigValue(key, config.Get(key))
		}
	}
	return result
}

func hasConfigKey(settings map[string]any, key string) bool {
	for configuredKey := range settings {
		if strings.EqualFold(configuredKey, key) {
			return true
		}
	}
	return false
}

func configSectionValues(config *viper.Viper, section string, keys []string) (map[string]any, bool) {
	sectionValue := config.Get(section)
	values := map[string]any{}
	if source, ok := sectionValue.(map[string]any); ok {
		for key, value := range source {
			values[strings.ToLower(key)] = value
		}
	}
	sectionInConfig := config.InConfig(section)
	sectionPresent := sectionValue != nil || sectionInConfig
	for _, key := range keys {
		path := section + "." + key
		if config.IsSet(path) {
			values[key] = coerceConfigValue(path, config.Get(path))
			sectionPresent = true
		}
	}
	if sectionPresent && sectionValue == nil && sectionInConfig && len(values) == 0 {
		return nil, true
	}
	return values, sectionPresent
}

func coerceConfigValue(key string, value any) any {
	text, ok := value.(string)
	if !ok {
		return value
	}
	switch key {
	case configRefreshKey, victoriaMetricsTimeoutPath:
		if number, err := common.GetFloatVal(text); err == nil {
			return number
		}
	case configMQTTPortPath:
		if number, err := common.GetInt64Val(text); err == nil {
			converted := int(number)
			if int64(converted) == number {
				return converted
			}
		}
	}
	return value
}

func configPathOrDefault(path string) string {
	if path != "" {
		return path
	}
	return defaultConfigPath()
}

func configureLogger(levelValue any, output io.Writer) error {
	levelName, ok := levelValue.(string)
	if !ok {
		return fmt.Errorf("log_level must be a string, got %T", levelValue)
	}
	level, err := log.ParseLevel(strings.ToLower(strings.TrimSpace(levelName)))
	if err != nil {
		return fmt.Errorf("invalid log_level %q: %w", levelName, err)
	}
	log.SetOutput(output)
	log.SetLevel(level)
	log.SetReportCaller(level == log.DebugLevel || level == log.TraceLevel)
	log.SetFormatter(&prefixed.TextFormatter{
		DisableColors:   true,
		FullTimestamp:   true,
		TimestampFormat: time.RFC1123,
	})
	return nil
}

func configValueDefault(config map[string]any, key string, fallback any) any {
	if value, ok := config[key]; ok {
		return value
	}
	return fallback
}
