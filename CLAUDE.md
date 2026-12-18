# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Commands

```bash
# Build
go build ./...

# Lint (golangci-lint v2 required)
golangci-lint run ./...

# All tests (needs Docker)
go test ./...

# Without Docker
SKIP_MQTT=1 SKIP_VM=1 go test ./...
```

## Architecture

`main.go` calls `cmd.Execute()`. In `cmd/`: `rootcmd.go` (flags, config), `reader.go` (poll loop),
`powerwall.go` (gateway client), `outputs.go` (MQTT and VictoriaMetrics). Shared helpers come from
`github.com/tommi2day/gomodules/common`. `test/testinit.go` sets up the test directories.

Never commit a real `read_powerwall.yml`; `etc/read_powerwall_config.yml` is the placeholder example.
