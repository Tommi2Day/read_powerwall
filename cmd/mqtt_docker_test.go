package cmd

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strconv"
	"testing"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/ory/dockertest/v4"
	"github.com/tommi2day/gomodules/common"
)

// NanoMQ listens anonymously on 0.0.0.0:1883 with its default config.
// The Eclipse broker image is not used: in the GitLab Docker-in-Docker service its
// broker binary cannot open any file (its config or the OpenSSL config), even as root.
const mqttRepo = "docker.io/emqx/nanomq"
const mqttRepoTag = "0.24.4"
const mqttContainerTimeout = 120
const mqttPort = 18883

var mqttHost = common.GetEnv("MQTT_HOST", "127.0.0.1")
var mqttcontainerName string

// prepareMqttContainer creates a NanoMQ MQTT broker Docker Container listening anonymously on mqttHost:mqttPort
func prepareMqttContainer() (resource dockertest.ClosableResource, err error) {
	if os.Getenv("SKIP_MQTT") != "" {
		err = fmt.Errorf("skipping MQTT Container in CI environment")
		return
	}
	mqttcontainerName = os.Getenv("MQTT_CONTAINER_NAME")
	if mqttcontainerName == "" {
		mqttcontainerName = "read_powerwall-mqtt"
	}

	var pool dockertest.ClosablePool
	pool, err = common.GetDockerPool()
	if err != nil || pool == nil {
		err = fmt.Errorf("cannot attach to docker: %v", err)
		return
	}

	vendorImagePrefix := os.Getenv("VENDOR_IMAGE_PREFIX")
	repoString := vendorImagePrefix + mqttRepo

	ctx := context.Background()
	fmt.Printf("Try to start docker container for %s:%s\n", repoString, mqttRepoTag)
	resource, err = pool.Run(ctx, repoString,
		dockertest.WithTag(mqttRepoTag),
		dockertest.WithHostname(mqttcontainerName),
		dockertest.WithName(mqttcontainerName),
		dockertest.WithContainerConfig(func(config *container.Config) {
			if config.ExposedPorts == nil {
				config.ExposedPorts = network.PortSet{}
			}
			config.ExposedPorts[network.MustParsePort("1883/tcp")] = struct{}{}
		}),
		dockertest.WithHostConfig(func(config *container.HostConfig) {
			// no AutoRemove: keep a crashed broker around so its logs can be reported,
			// common.DestroyDockerContainer removes it after the test
			config.RestartPolicy = container.RestartPolicy{Name: container.RestartPolicyDisabled}
			config.PortBindings = network.PortMap{
				network.MustParsePort("1883/tcp"): {
					{HostIP: netip.MustParseAddr("0.0.0.0"), HostPort: strconv.Itoa(mqttPort)},
				},
			}
		}),
	)
	if err != nil {
		err = fmt.Errorf("error starting mqtt docker container: %v", err)
		return
	}

	address := net.JoinHostPort(mqttHost, strconv.Itoa(mqttPort))
	fmt.Printf("Wait to successfully connect to MQTT with %s (max %ds)...\n", address, mqttContainerTimeout)
	start := time.Now()
	var lastErr error
	if err = pool.Retry(ctx, mqttContainerTimeout*time.Second, func() error {
		client := mqtt.NewClient(mqttTestClientOptions("read_powerwall-probe"))
		token := client.Connect()
		if !token.WaitTimeout(5 * time.Second) {
			lastErr = fmt.Errorf("timeout connecting to %s", address)
			return lastErr
		}
		if lastErr = token.Error(); lastErr != nil {
			return lastErr
		}
		client.Disconnect(0)
		return nil
	}); err != nil {
		logCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		stdout, stderr, logErr := resource.Logs(logCtx)
		err = fmt.Errorf("%v (last error: %v; container logs: stdout=%q stderr=%q logerr=%v)", err, lastErr, stdout, stderr, logErr)
		fmt.Printf("Could not connect to MQTT Container: %s\n", err)
		return
	}
	fmt.Printf("MQTT Container is available after %s\n", time.Since(start).Round(time.Millisecond))
	return
}

func mqttTestClientOptions(clientID string) *mqtt.ClientOptions {
	return mqtt.NewClientOptions().
		AddBroker("tcp://" + net.JoinHostPort(mqttHost, strconv.Itoa(mqttPort))).
		SetClientID(clientID).
		SetConnectTimeout(5 * time.Second).
		SetAutoReconnect(false).
		SetConnectRetry(false).
		SetProtocolVersion(4)
}

// subscribeMqttTest subscribes to topic on the test broker and returns a channel receiving the first payload
func subscribeMqttTest(t *testing.T, topic string) <-chan []byte {
	t.Helper()
	received := make(chan []byte, 1)
	subscriber := mqtt.NewClient(mqttTestClientOptions("read_powerwall-subscriber-" + strconv.FormatInt(time.Now().UnixNano(), 10)))
	token := subscriber.Connect()
	if !token.WaitTimeout(6*time.Second) || token.Error() != nil {
		t.Fatalf("connect to test MQTT broker: %v", token.Error())
	}
	t.Cleanup(func() { subscriber.Disconnect(0) })
	token = subscriber.Subscribe(topic, 0, func(_ mqtt.Client, message mqtt.Message) {
		select {
		case received <- append([]byte(nil), message.Payload()...):
		default:
		}
	})
	if !token.WaitTimeout(6*time.Second) || token.Error() != nil {
		t.Fatalf("subscribe to %s: %v", topic, token.Error())
	}
	return received
}

// waitForMqttTestMessage waits for the first message received by subscribeMqttTest
func waitForMqttTestMessage(t *testing.T, received <-chan []byte) []byte {
	t.Helper()
	select {
	case payload := <-received:
		return payload
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for MQTT message")
		return nil
	}
}
