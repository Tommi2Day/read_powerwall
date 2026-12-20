# read_powerwall

Poll a Tesla Powerwall gateway and optionally publish readings to MQTT and VictoriaMetrics.

[![CI](https://github.com/Tommi2Day/read_powerwall/actions/workflows/main.yml/badge.svg)](https://github.com/Tommi2Day/read_powerwall/actions/workflows/main.yml)
[![coverage](docs/coverage.svg)](https://github.com/Tommi2Day/read_powerwall/actions/workflows/main.yml)
![GitHub release (latest SemVer)](https://img.shields.io/github/v/release/tommi2day/read_powerwall)

## Setup

- Build the executable with the Go version specified in `go.mod`:

  ```sh
  go build -o read_powerwall .
  ```

- Copy [`etc/read_powerwall_config.yml`](etc/read_powerwall_config.yml) to a config location and replace every placeholder before starting the reader. The example contains credentials only as placeholders; do not commit real passwords.
- Run once from a terminal to verify gateway and output connectivity:

  ```sh
  ./read_powerwall --config /etc/read_powerwall/read_powerwall.yml
  ```

The default config filename is `read_powerwall.yml` or `read_powerwall.yaml`. Without `--config`, the reader searches `/etc/read_powerwall`, `$HOME/etc`, `$HOME/.read_powerwall`, then the current directory; the first file found wins. An explicit `--config` path must exist. Stop the polling process with Ctrl+C.

For Linux systemd installations, the provided [`etc/read_powerwall.service`](etc/read_powerwall.service) uses `/usr/bin/read_powerwall` and `/etc/read_powerwall/read_powerwall.yml`. After installing the binary and editing the config, install and start the unit:

```sh
sudo install -d -m 750 /etc/read_powerwall
sudo install -m 600 etc/read_powerwall_config.yml /etc/read_powerwall/read_powerwall.yml
sudoedit /etc/read_powerwall/read_powerwall.yml
sudo install -m 755 read_powerwall /usr/bin/read_powerwall
sudo install -m 644 etc/read_powerwall.service /etc/systemd/system/read_powerwall.service
sudo systemctl daemon-reload
sudo systemctl enable --now read_powerwall
sudo systemctl status read_powerwall
```

DEB, RPM, and APK packages include the unit at `/usr/share/doc/read_powerwall/read_powerwall.service`, but do not install it into systemd automatically. Install it manually:

```sh
sudo install -m 644 /usr/share/doc/read_powerwall/read_powerwall.service /etc/systemd/system/read_powerwall.service
```

Then run `systemctl daemon-reload` and enable the service as above. The tar.gz and zip archives do not include a unit file; obtain `etc/read_powerwall.service` from the matching source release if needed. Package upgrades preserve local changes to the config, so edit `/etc/read_powerwall/read_powerwall.yml` in place rather than copying the example over it.

Edit the installed config and replace its placeholders before enabling the service. The example unit runs as `root`; adapt `User` and `Group` to a dedicated account if your deployment uses one, and ensure that account can read the config.

## Configuration

The complete safe example is [`etc/read_powerwall_config.yml`](etc/read_powerwall_config.yml). It includes placeholder gateway and output settings. Remove an output section or set it to `null` to disable that output.

| Setting | Required | Default / behavior |
| --- | --- | --- |
| `tesla.gwhost` | No | `tesla`; a host without a scheme uses HTTPS. |
| `tesla.gwemail` | No | Empty string. |
| `tesla.gwpass` | No | Empty string. |
| `Refresh` | Yes | Poll interval in seconds; must be nonnegative. |
| `log_level` | No | `error`; accepts `panic`, `fatal`, `error`, `warn`, `info`, `debug`, or `trace` (case-insensitive). |
| `mqtt.mqtthost` | No | `mqtt`. |
| `mqtt.mqttport` | No | `1883`. |
| `mqtt.mqtttopic` | No | `TESLA-PWGW/status`. |
| `mqtt.mqttuser`, `mqtt.mqttpass` | No | No authentication unless both are set and non-null. |
| `victoriametrics.url` | No | `http://victoriametrics:8428`; `/write?precision=s` is appended to the URL path. |
| `victoriametrics.measurement` | No | `Tesla`. |
| `victoriametrics.job` | No | `dataload`; must be a nonempty string without newlines. |
| `victoriametrics.instance` | No | Local hostname; must be a nonempty string without newlines. |
| `victoriametrics.timeout` | No | `5` seconds. |
| `victoriametrics.user`, `victoriametrics.password` | No | HTTP Basic authentication is used only when both are set and non-null. |

Configuration precedence is command-line flag, environment variable, then YAML file. `--config` selects a config file. `--log-level <level>`, or its shorthands `--debug` and `--info`, overrides the configured logging level; only one of these three may be given. Other settings can be overridden using the `READ_POWERWALL_` prefix and underscores for nested keys, for example:

```sh
READ_POWERWALL_TESLA_GWHOST=powerwall.example READ_POWERWALL_REFRESH=15 ./read_powerwall --config ./read_powerwall.yml
```

Set `READ_POWERWALL_MQTT_MQTTPORT` to override the MQTT port. Log-level names are trimmed and case-insensitive; an invalid, empty, non-string, or explicitly null `log_level` is rejected before polling. Debug and trace logging include caller information. Protect the config file and logs from unauthorized access.

Log messages go to stderr. At `info` level and below, every poll logs one line with the readings (power in watts, `percentage` is the battery charge):

```text
Readings: timestamp=2026-12-18T17:22:00-05:00 load=1104.5 battery=-590 site=0 solar=1686 percentage=55.5
```

The info-line `timestamp` is shown as local time in RFC3339 format, including the local UTC offset; the timestamp in published data remains Unix seconds. Negative `solar` values and `site` values between -50 and 50 are set to 0 before publication. At the default level `error` no readings are shown; for the systemd service set `log_level: info` to see them in the journal.

Gateway TLS certificates are not verified because Powerwall gateways commonly use self-signed certificates. MQTT uses unencrypted TCP; use it only on a trusted network or through a secure tunnel. Use HTTPS for VictoriaMetrics credentials and protect secrets at rest. MQTT publishes with QoS 0, so broker receipt and subscriber delivery are not confirmed; MQTT failures stop polling. VictoriaMetrics write, connection, and invalid-reading failures are logged but do not stop polling.

The application uses parsing helpers from [`github.com/tommi2day/gomodules/common`](https://github.com/Tommi2Day/gomodules).

## read_powerwall tool reference

Run `read_powerwall --help` for the current command summary:

```text
Read Powerwall gateway measurements and optionally publish them to MQTT and VictoriaMetrics.

Usage:
  read_powerwall [config-file] [flags]
  read_powerwall [command]

Available Commands:
  completion  Generate the autocompletion script for the specified shell
  help        Help about any command
  version     Print version information

Flags:
  -C, --config string        config file name
      --debug[=true|false]   shorthand for --log-level debug
  -h, --help[=true|false]    help for read_powerwall
      --info[=true|false]    shorthand for --log-level info
      --log-level string     logging level (panic, fatal, error, warn, info, debug, trace)

Use "read_powerwall [command] --help" for more information about a command.
```

Examples:

```sh
read_powerwall --config /path/to/read_powerwall.yml
read_powerwall -C /path/to/read_powerwall.yml --log-level info
read_powerwall --debug
read_powerwall /path/to/read_powerwall.yml
read_powerwall version
```

The positional config path is retained for compatibility; prefer `--config`. The `version` command does not load configuration and prints the executable name, version, commit, and build date. A local build currently prints:

```text
read_powerwall version not set (snapshot - undefined)
```

Release builds can inject metadata using the `github.com/tommi2day/read_powerwall/cmd.Name`, `github.com/tommi2day/read_powerwall/cmd.Version`, `github.com/tommi2day/read_powerwall/cmd.Commit`, and `github.com/tommi2day/read_powerwall/cmd.Date` linker variables.

## Grafana dashboard

[`grafana/read_powerwall_dashboard.json`](grafana/read_powerwall_dashboard.json) shows the data stored in VictoriaMetrics. The screenshot uses synthetic demo data.

1. In Grafana add a data source of type **Prometheus** with the VictoriaMetrics URL, e.g. `http://victoriametrics:8428`.
2. Open **Dashboards → New → Import**, upload the JSON file and pick a folder.
3. Select data source, job and instance at the top of the dashboard.

DEB, RPM, and APK packages install the file to `/usr/share/doc/read_powerwall/`; the tar.gz and zip archives contain it too.

![Current values, power and charge history, energy totals and energy per day](docs/images/dashboard.png)

| Section | Content |
| --- | --- |
| **Now** | Solar, house consumption, grid and Powerwall power, battery charge |
| **History** | Power of solar, house, grid and Powerwall; battery charge |
| **Energy** | Solar produced, consumed, grid import and feed-in, charged and discharged energy, self-sufficiency and self-consumption of the selected time range; energy per day of the last 14 days and today |

Notes:

- Grid power is positive for import and negative for feed-in. Powerwall power is positive while discharging and negative while charging.
- The dashboard finds `<measurement>_load`, `_battery`, `_site`, `_solar` and `_percentage` for the measurement `Tesla` in any case. Adjust the queries if you set a different `measurement`.
- One job and instance are shown at a time. The default instance is the hostname; set `victoriametrics.instance` to keep the history together when the reader moves to another host.
- Energy is calculated from the power values with a resolution of one minute, not from the meter counters of the gateway, so it is an approximation. Gaps in the data count as no energy. A `Refresh` of more than 120 seconds leaves gaps.
- Days in **Energy per day** are split at 00:00 UTC.

## Testing

Run all tests (unit and Docker-backed) with:

```sh
go test ./...
```

The Docker-backed tests (`cmd/*_docker_test.go`, same pattern as pwcli) start NanoMQ `0.24.4` (MQTT broker) and VictoriaMetrics `v1.158.0` containers through dockertest and run as part of the normal `go test ./...`. They generate temporary configuration and test the MQTT and VictoriaMetrics outputs and the Cobra command against a local TLS mock Powerwall gateway; no real gateway or credentials are used. Docker and permission to pull the images are required.

The containers publish fixed host ports `18883` (MQTT) and `18428` (VictoriaMetrics) and are removed after the tests. Supported environment variables:

| Variable | Purpose |
| --- | --- |
| `SKIP_MQTT`, `SKIP_VM` | skip the MQTT / VictoriaMetrics docker tests |
| `MQTT_HOST`, `VM_HOST` | host where the published ports are reachable (default `127.0.0.1`, set it when Docker runs on another host) |
| `MQTT_CONTAINER_NAME`, `VM_CONTAINER_NAME` | override container names |
| `VENDOR_IMAGE_PREFIX` | pull the test images through a registry mirror |

Run without Docker:

```sh
SKIP_MQTT=1 SKIP_VM=1 go test ./...
```

## License

GPL-3.0, see [LICENSE](LICENSE).
