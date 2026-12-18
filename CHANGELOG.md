# Changelog read_powerwall

## [v1.1.1 - 2026-12-18]
- DEB, RPM, and APK package upgrades preserve local changes to the configuration file
- the info-line timestamp is shown in local RFC3339 time; published timestamps remain Unix seconds 

## [v1.1.0 - 2026-12-18]
- new flags `--debug` and `--info` as shorthands for `--log-level`
- default config search order: `/etc/read_powerwall`, `$HOME/etc`, `$HOME/.read_powerwall`, current directory
- readings are logged as one info line instead of being printed to stdout

## [v1.0.1 - 2026-12-17]
initial release