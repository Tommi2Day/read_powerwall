package cmd

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/tommi2day/gomodules/common"
)

const (
	powerwallLoginPath         = "/api/login/Basic"
	powerwallStatusPath        = "/api/status"
	powerwallMetersPath        = "/api/meters/aggregates"
	powerwallStateOfEnergyPath = "/api/system_status/soe"
	powerwallAuthCookieName    = "AuthCookie"
)

type powerwallClient struct {
	baseURL    string
	httpClient *http.Client
}

func newPowerwallClient(endpoint string) (*powerwallClient, error) {
	endpoint = strings.TrimSpace(endpoint)
	if endpoint == "" {
		return nil, errors.New("powerwall gateway host is empty")
	}
	if !strings.Contains(endpoint, "://") {
		endpoint = "https://" + endpoint
	}
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") {
		return nil, errors.New("powerwall gateway URL must be a host or an HTTP(S) URL")
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, fmt.Errorf("create Powerwall cookie jar: %w", err)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// #nosec G402 -- Tesla gateways commonly use self-signed certificates.
	transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	return &powerwallClient{
		baseURL:    strings.TrimRight(parsed.String(), "/"),
		httpClient: &http.Client{Timeout: 20 * time.Second, Jar: jar, Transport: transport},
	}, nil
}

func (p *powerwallClient) close() {
	p.httpClient.CloseIdleConnections()
}

func (p *powerwallClient) isAuthenticated() bool {
	endpoint, err := url.Parse(p.baseURL + powerwallStatusPath)
	if err != nil {
		return false
	}
	for _, cookie := range p.httpClient.Jar.Cookies(endpoint) {
		if cookie.Name == powerwallAuthCookieName {
			return true
		}
	}
	return false
}

func (p *powerwallClient) login(ctx context.Context, password, email string) error {
	payload := map[string]any{
		"username":        "customer",
		passwordConfigKey: password,
		"email":           email,
		"force_sm_off":    false,
	}
	_, err := p.requestJSON(ctx, http.MethodPost, powerwallLoginPath, payload)
	if err != nil {
		return fmt.Errorf("powerwall login failed: %w", err)
	}
	return nil
}

func (p *powerwallClient) getData(ctx context.Context, config map[string]any) (map[string]any, error) {
	gatewayHost := stringValue(config["gwhost"], "tesla")
	password := stringValue(config["gwpass"], "")
	email := stringValue(config["gwemail"], "")
	data := map[string]any{timestampDataKey: time.Now().Unix()}

	if !p.isAuthenticated() {
		debug("Not authenticated, Login")
		if err := p.login(ctx, password, email); err != nil {
			return nil, fmt.Errorf("query Powerwall %s: %w", gatewayHost, err)
		}
	}

	status, err := p.requestJSON(ctx, http.MethodGet, powerwallStatusPath, nil)
	if err != nil {
		return nil, fmt.Errorf("query Powerwall %s: %w", gatewayHost, err)
	}
	debug(status)

	meters, err := p.requestJSON(ctx, http.MethodGet, powerwallMetersPath, nil)
	if err != nil {
		return nil, fmt.Errorf("query Powerwall %s: %w", gatewayHost, err)
	}
	for _, meterName := range []string{loadReadingKey, batteryReadingKey, siteReadingKey, solarReadingKey} {
		meter, ok := meters[meterName].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("powerwall meter %s is unavailable", meterName)
		}
		power, ok := numberValue(meter["instant_power"])
		if !ok {
			return nil, fmt.Errorf("powerwall meter %s has no numeric instant_power", meterName)
		}
		data[meterName] = roundToEven(power, 2)
		debug(fmt.Sprintf("%s: %.2f", meterName, data[meterName]))
	}

	if data[solarReadingKey].(float64) < 0 {
		data[solarReadingKey] = float64(0)
	}
	gridPower := data[siteReadingKey].(float64)
	if gridPower < 50 && gridPower > -50 {
		data[siteReadingKey] = float64(0)
	}

	charge, err := p.requestJSON(ctx, http.MethodGet, powerwallStateOfEnergyPath, nil)
	if err != nil {
		return nil, fmt.Errorf("query Powerwall %s: %w", gatewayHost, err)
	}
	percentage, ok := numberValue(charge[percentageReadingKey])
	if !ok {
		return nil, errors.New("powerwall state-of-energy response has no numeric percentage")
	}
	data[percentageReadingKey] = roundToEven(percentage, 1)
	debug(fmt.Sprintf("percent: %.1f", percentage))
	logReadings(data)
	return data, nil
}

func (p *powerwallClient) requestJSON(ctx context.Context, method, path string, payload any) (result map[string]any, resultErr error) {
	var body io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("encode Powerwall request: %w", err)
		}
		body = strings.NewReader(string(encoded))
	}
	request, err := http.NewRequestWithContext(ctx, method, p.baseURL+path, body)
	if err != nil {
		return nil, fmt.Errorf("create Powerwall request for %s", path)
	}
	request.Header.Set("Accept", "application/json")
	if payload != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := p.httpClient.Do(request)
	if err != nil {
		return nil, fmt.Errorf("powerwall request %s failed: %w", path, err)
	}
	defer func() {
		if err := response.Body.Close(); err != nil {
			resultErr = errors.Join(resultErr, fmt.Errorf("close Powerwall response from %s: %w", path, err))
		}
	}()
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("read Powerwall response from %s", path)
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("powerwall request %s returned HTTP %s", path, response.Status)
	}
	var decoded map[string]any
	if len(responseBody) == 0 {
		return map[string]any{}, nil
	}
	if err := json.Unmarshal(responseBody, &decoded); err != nil {
		return nil, fmt.Errorf("invalid JSON response from Powerwall endpoint %s", path)
	}
	if _, ok := decoded["error"]; ok {
		return nil, fmt.Errorf("powerwall endpoint %s returned an API error", path)
	}
	return decoded, nil
}

func logReadings(data map[string]any) {
	parts := make([]string, 0, len(data))
	for _, key := range orderedDataKeys(data) {
		value := data[key]
		if key == timestampDataKey {
			if timestamp, ok := numberValue(value); ok && !math.IsNaN(timestamp) && !math.IsInf(timestamp, 0) {
				value = time.Unix(int64(timestamp), 0).Local().Format(time.RFC3339)
			}
		}
		parts = append(parts, fmt.Sprintf("%s=%v", key, value))
	}
	debug("Readings: "+strings.Join(parts, " "), "INFO")
}

func roundToEven(value float64, precision int) float64 {
	result, _ := common.GetFloatVal(strconv.FormatFloat(value, 'f', precision, 64))
	return result
}
