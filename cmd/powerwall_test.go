package cmd

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

const (
	powerwallTestPassword      = "password"
	powerwallTestEmail         = "user@example.com"
	powerwallHostConfigKey     = "gwhost"
	powerwallEmailConfigKey    = "gwemail"
	powerwallPasswordConfigKey = "gwpass"
)

type powerwallTestGateway struct {
	requests      []string
	logins        int
	meterRequests int
}

func startPowerwallTestGateway(t *testing.T) (*httptest.Server, *powerwallTestGateway) {
	t.Helper()
	state := &powerwallTestGateway{}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		state.serve(t, w, r)
	}))
	t.Cleanup(server.Close)
	return server, state
}

func (gateway *powerwallTestGateway) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	gateway.requests = append(gateway.requests, r.Method+" "+r.URL.Path)
	if r.URL.Path == powerwallLoginPath {
		gateway.serveLogin(t, w, r)
		return
	}
	assertPowerwallTestCookie(t, r)
	switch r.URL.Path {
	case powerwallStatusPath:
		writePowerwallTestBody(t, w, `{}`)
	case powerwallMetersPath:
		gateway.serveMeters(t, w)
	case powerwallStateOfEnergyPath:
		gateway.serveStateOfEnergy(t, w)
	default:
		http.NotFound(w, r)
	}
}

func (gateway *powerwallTestGateway) serveLogin(t *testing.T, w http.ResponseWriter, r *http.Request) {
	var login map[string]any
	if err := json.NewDecoder(r.Body).Decode(&login); err != nil {
		t.Errorf("decode login: %v", err)
	}
	want := map[string]any{"username": "customer", passwordConfigKey: powerwallTestPassword, "email": powerwallTestEmail, "force_sm_off": false}
	if !reflect.DeepEqual(login, want) {
		t.Errorf("login = %v, want %v", login, want)
	}
	gateway.logins++
	http.SetCookie(w, powerwallTestCookie("test", 0))
	writePowerwallTestBody(t, w, `{}`)
}

func (gateway *powerwallTestGateway) serveMeters(t *testing.T, w http.ResponseWriter) {
	gateway.meterRequests++
	if gateway.meterRequests == 3 {
		writePowerwallTestBody(t, w, `{"load":{"instant_power":123.456},"battery":{"instant_power":-4.126},"site":{"instant_power":50},"solar":{"instant_power":1.23}}`)
		return
	}
	writePowerwallTestBody(t, w, `{"load":{"instant_power":123.456},"battery":{"instant_power":-4.126},"site":{"instant_power":49.99},"solar":{"instant_power":-1.23}}`)
}

func (gateway *powerwallTestGateway) serveStateOfEnergy(t *testing.T, w http.ResponseWriter) {
	if gateway.logins == 1 {
		http.SetCookie(w, powerwallTestCookie("", -1))
	}
	writePowerwallTestBody(t, w, `{"percentage":87.64}`)
}

func powerwallTestCookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name: powerwallAuthCookieName, Value: value, Path: "/", MaxAge: maxAge,
		Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
	}
}

func assertPowerwallTestCookie(t *testing.T, r *http.Request) {
	t.Helper()
	cookie, err := r.Cookie(powerwallAuthCookieName)
	if err != nil {
		t.Errorf("missing authentication cookie: %v", err)
		return
	}
	if cookie.Value != "test" {
		t.Errorf("authentication cookie value = %q, want test", cookie.Value)
	}
}

func writePowerwallTestBody(t *testing.T, w http.ResponseWriter, body string) {
	t.Helper()
	if _, err := io.WriteString(w, body); err != nil {
		t.Errorf("write Powerwall test response: %v", err)
	}
}

func TestPowerwallGetData(t *testing.T) {
	server, gateway := startPowerwallTestGateway(t)
	client, err := newPowerwallClient(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.close)
	config := map[string]any{powerwallHostConfigKey: server.URL, powerwallEmailConfigKey: powerwallTestEmail, powerwallPasswordConfigKey: powerwallTestPassword}
	for i := 0; i < 3; i++ {
		data, err := client.getData(context.Background(), config)
		if err != nil {
			t.Fatalf("getData: %v", err)
		}
		assertPowerwallReadings(t, data, i == 2)
	}
	if gateway.logins != 2 {
		t.Errorf("login count = %d, want 2 after cookie expiration", gateway.logins)
	}
	assertPowerwallRequests(t, gateway.requests)
}

func assertPowerwallReadings(t *testing.T, data map[string]any, lastReading bool) {
	t.Helper()
	want := map[string]float64{loadReadingKey: 123.46, batteryReadingKey: -4.13, siteReadingKey: 0, solarReadingKey: 0, percentageReadingKey: 87.6}
	if lastReading {
		want[siteReadingKey] = 50
		want[solarReadingKey] = 1.23
	}
	for key, expected := range want {
		if data[key] != expected {
			t.Errorf("%s = %v, want %v", key, data[key], expected)
		}
	}
}

func assertPowerwallRequests(t *testing.T, requests []string) {
	t.Helper()
	want := []string{
		http.MethodPost + " " + powerwallLoginPath,
		http.MethodGet + " " + powerwallStatusPath,
		http.MethodGet + " " + powerwallMetersPath,
		http.MethodGet + " " + powerwallStateOfEnergyPath,
		http.MethodPost + " " + powerwallLoginPath,
		http.MethodGet + " " + powerwallStatusPath,
		http.MethodGet + " " + powerwallMetersPath,
		http.MethodGet + " " + powerwallStateOfEnergyPath,
		http.MethodGet + " " + powerwallStatusPath,
		http.MethodGet + " " + powerwallMetersPath,
		http.MethodGet + " " + powerwallStateOfEnergyPath,
	}
	if !reflect.DeepEqual(requests, want) {
		t.Errorf("requests = %v, want %v", requests, want)
	}
}

func TestPowerwallErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		code int
	}{
		{name: "unauthorized", body: `{}`, code: http.StatusUnauthorized},
		{name: "api error", body: `{"error":"login denied"}`, code: http.StatusOK},
		{name: "invalid JSON", body: `{`, code: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.code)
				writePowerwallTestBody(t, w, tc.body)
			}))
			defer server.Close()
			client, err := newPowerwallClient(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			defer client.close()
			if err := client.login(context.Background(), powerwallTestPassword, ""); err == nil {
				t.Fatal("expected login error")
			}
		})
	}
}

func TestRoundToEven(t *testing.T) {
	for _, tc := range []struct {
		value     float64
		precision int
		want      float64
	}{
		{2.675, 2, 2.67},
		{2.685, 2, 2.69},
		{2.5, 0, 2},
		{3.5, 0, 4},
		{-2.675, 2, -2.67},
	} {
		if got := roundToEven(tc.value, tc.precision); got != tc.want {
			t.Errorf("roundToEven(%v, %d) = %v, want %v", tc.value, tc.precision, got, tc.want)
		}
	}
}
