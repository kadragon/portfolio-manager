package services_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/kadragon/portfolio-manager/internal/numeric"
	"github.com/kadragon/portfolio-manager/internal/services"
)

func TestNewFixedExchangeRateService(t *testing.T) {
	rate, _ := numeric.FromString("1300")
	s := services.NewFixedExchangeRateService(rate)
	got := s.GetUSDKRW()
	if got.String() != "1300" {
		t.Errorf("GetUSDKRW() = %q, want 1300", got.String())
	}
}

type mockEximClient struct {
	err error
}

func (m *mockEximClient) FetchUSDRate(string) (float64, error) {
	return 0, m.err
}

func TestEximExchangeRateServiceAllFail(t *testing.T) {
	client := &mockEximClient{err: fmt.Errorf("network error")}
	s := services.NewEximExchangeRateService(client)
	got := s.GetUSDKRW()
	if !got.IsZero() {
		t.Errorf("all-fail should return zero, got %q", got.String())
	}
}

func TestEximClientFetchUSDRate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `[{"cur_unit":"USD","deal_bas_r":"1,320.50"},{"cur_unit":"JPY","deal_bas_r":"8.50"}]`)
	}))
	defer srv.Close()

	client := &services.EximClient{HTTPClient: srv.Client(), BaseURL: srv.URL, AuthKey: "test"}
	rate, err := client.FetchUSDRate("20260103")
	if err != nil {
		t.Fatalf("FetchUSDRate: %v", err)
	}
	if rate != 1320.50 {
		t.Errorf("rate = %v, want 1320.50", rate)
	}
}

func TestEximClientFetchUSDRateNotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `[{"cur_unit":"JPY","deal_bas_r":"8.50"}]`)
	}))
	defer srv.Close()

	client := &services.EximClient{HTTPClient: srv.Client(), BaseURL: srv.URL, AuthKey: "test"}
	_, err := client.FetchUSDRate("20260103")
	if err == nil {
		t.Error("expected error when USD not in response")
	}
}

func TestEximClientFetchUSDRateHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	client := &services.EximClient{HTTPClient: srv.Client(), BaseURL: srv.URL, AuthKey: "test"}
	_, err := client.FetchUSDRate("20260103")
	if err == nil {
		t.Error("expected error on HTTP 503")
	}
}
