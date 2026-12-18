package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/ory/dockertest/v4"
	"github.com/tommi2day/gomodules/common"
)

const vmRepo = "docker.io/victoriametrics/victoria-metrics"
const vmRepoTag = "v1.158.0"
const vmContainerTimeout = 120
const vmPort = 18428

var vmHost = common.GetEnv("VM_HOST", "127.0.0.1")
var vmAddress = fmt.Sprintf("http://%s:%d", vmHost, vmPort)
var vmcontainerName string

// prepareVictoriaMetricsContainer creates a VictoriaMetrics Docker Container reachable at vmAddress
func prepareVictoriaMetricsContainer() (resource dockertest.ClosableResource, err error) {
	if os.Getenv("SKIP_VM") != "" {
		err = fmt.Errorf("skipping VictoriaMetrics Container in CI environment")
		return
	}
	vmcontainerName = os.Getenv("VM_CONTAINER_NAME")
	if vmcontainerName == "" {
		vmcontainerName = "read_powerwall-victoriametrics"
	}

	var pool dockertest.ClosablePool
	pool, err = common.GetDockerPool()
	if err != nil || pool == nil {
		err = fmt.Errorf("cannot attach to docker: %v", err)
		return
	}

	vendorImagePrefix := os.Getenv("VENDOR_IMAGE_PREFIX")
	repoString := vendorImagePrefix + vmRepo

	ctx := context.Background()
	fmt.Printf("Try to start docker container for %s:%s\n", repoString, vmRepoTag)
	resource, err = pool.Run(ctx, repoString,
		dockertest.WithTag(vmRepoTag),
		dockertest.WithHostname(vmcontainerName),
		dockertest.WithName(vmcontainerName),
		dockertest.WithHostConfig(func(config *container.HostConfig) {
			// set AutoRemove to true so that stopped container goes away by itself
			config.AutoRemove = true
			config.RestartPolicy = container.RestartPolicy{Name: container.RestartPolicyDisabled}
			config.PortBindings = network.PortMap{
				network.MustParsePort("8428/tcp"): {
					{HostIP: netip.MustParseAddr("0.0.0.0"), HostPort: strconv.Itoa(vmPort)},
				},
			}
		}),
	)
	if err != nil {
		err = fmt.Errorf("error starting victoriametrics docker container: %v", err)
		return
	}

	readyURL := vmAddress + "/-/ready"
	fmt.Printf("Wait to successfully connect to VictoriaMetrics with %s (max %ds)...\n", readyURL, vmContainerTimeout)
	start := time.Now()
	client := &http.Client{Timeout: 2 * time.Second}
	if err = pool.Retry(ctx, vmContainerTimeout*time.Second, func() error {
		resp, e := client.Get(readyURL)
		if e != nil {
			return e
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("status code not OK: %s", resp.Status)
		}
		return nil
	}); err != nil {
		fmt.Printf("Could not connect to VictoriaMetrics Container: %s\n", err)
		return
	}
	fmt.Printf("VictoriaMetrics Container is available after %s\n", time.Since(start).Round(time.Millisecond))
	return
}

// queryVictoriaMetrics runs an instant query and returns metric name -> value
func queryVictoriaMetrics(promQL string) (map[string]float64, error) {
	params := url.Values{}
	params.Set("query", promQL)
	params.Set("latency_offset", "1ms")
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(vmAddress + "/api/v1/query?" + params.Encode())
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("query returned %s: %s", resp.Status, body)
	}
	var result struct {
		Status string `json:"status"`
		Data   struct {
			Result []struct {
				Metric map[string]string `json:"metric"`
				Value  []any             `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err = json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("decode query response: %w", err)
	}
	if result.Status != "success" {
		return nil, fmt.Errorf("query status = %q", result.Status)
	}
	metrics := map[string]float64{}
	for _, series := range result.Data.Result {
		if len(series.Value) != 2 {
			continue
		}
		value, ok := series.Value[1].(string)
		if !ok {
			continue
		}
		if number, e := strconv.ParseFloat(value, 64); e == nil {
			metrics[series.Metric["__name__"]] = number
		}
	}
	return metrics, nil
}

// waitForVictoriaMetricsSeries polls until all wanted metric names are returned by query
func waitForVictoriaMetricsSeries(promQL string, names ...string) (map[string]float64, error) {
	deadline := time.Now().Add(30 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		metrics, err := queryVictoriaMetrics(promQL)
		if err == nil {
			complete := true
			for _, name := range names {
				if _, ok := metrics[name]; !ok {
					complete = false
					break
				}
			}
			if complete {
				return metrics, nil
			}
			lastErr = fmt.Errorf("query %s returned %v, want series %v", promQL, metrics, names)
		} else {
			lastErr = err
		}
		time.Sleep(500 * time.Millisecond)
	}
	return nil, lastErr
}
