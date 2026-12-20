package main

import (
	"encoding/json"
	"strconv"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
)

func newTestServer(t *testing.T) (*fiber.App, *Store, Config) {
	t.Helper()
	cfg := LoadConfig()
	cfg.LatencyMin = 0
	cfg.LatencyMax = 0
	cfg.DataMode = "offline"
	cfg.DBPath = ":memory:"
	cfg.IPNSecret = "test-secret"
	store, err := NewStore(cfg.DBPath)
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	data := NewDataService(cfg.DataMode, cfg.CurrenciesRefresh)
	s := &Server{cfg: cfg, store: store, data: data}
	app := fiber.New()
	app.Get("/v1/currencies", s.currencies)
	app.Get("/v1/estimate", s.estimate)
	app.Post("/v1/payment", s.createPayment)
	app.Get("/v1/payment/:id", s.getPayment)
	app.Get("/v1/payment", s.listPayments)
	app.Post("/v1/payout", s.createPayout)
	app.Get("/v1/payout", s.listPayouts)
	app.Get("/v1/payout/:id", s.getPayout)
	return app, store, cfg
}

func post(t *testing.T, app *fiber.App, path, body string) (int, []byte) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func get(t *testing.T, app *fiber.App, path string) (int, []byte) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func TestCreateAndGetPayment(t *testing.T) {
	app, _, _ := newTestServer(t)
	code, body := post(t, app, "/v1/payment", `{"price_amount":10,"price_currency":"usd","pay_currency":"btc","order_id":"o-1"}`)
	if code != 200 {
		t.Fatalf("create payment status=%d body=%s", code, body)
	}
	var p map[string]any
	_ = json.Unmarshal(body, &p)
	if p["payment_status"] != "waiting" {
		t.Fatalf("expected waiting, got %v", p["payment_status"])
	}
	id := strconv.FormatInt(int64(p["payment_id"].(float64)), 10)
	code, body = get(t, app, "/v1/payment/"+id)
	if code != 200 {
		t.Fatalf("get payment status=%d", code)
	}
	_ = json.Unmarshal(body, &p)
	if p["order_id"] != "o-1" {
		t.Fatalf("order_id mismatch: %v", p["order_id"])
	}
}

func TestPaymentMatchesSdkShape(t *testing.T) {
	app, _, _ := newTestServer(t)
	code, body := post(t, app, "/v1/payment", `{"price_amount":10,"price_currency":"usd","pay_currency":"btc","purchase_id":"p-1"}`)
	if code != 200 {
		t.Fatalf("create payment status=%d body=%s", code, body)
	}
	var p map[string]any
	_ = json.Unmarshal(body, &p)
	for _, f := range []string{
		"purchase_id", "outcome_amount", "outcome_currency", "valid_until",
		"amount_received", "type", "parent_payment_id", "payment_extra_ids",
		"fee", "smart_contract", "time_limit", "burning_percent", "payout_hash", "payin_hash",
	} {
		if _, ok := p[f]; !ok {
			t.Fatalf("payment response missing field %q: %s", f, body)
		}
	}
	if p["purchase_id"] != "p-1" {
		t.Fatalf("purchase_id not echoed: %v", p["purchase_id"])
	}
	if p["type"] != "standard" {
		t.Fatalf("expected type=standard, got %v", p["type"])
	}
}

func TestCreatePayoutMatchesPostman(t *testing.T) {
	app, _, _ := newTestServer(t)
	code, body := post(t, app, "/v1/payout", `{"withdrawals":[{"address":"TAddr","currency":"trx","amount":200}]}`)
	if code != 200 {
		t.Fatalf("create payout status=%d body=%s", code, body)
	}
	var r map[string]any
	_ = json.Unmarshal(body, &r)
	if _, ok := r["id"].(string); !ok {
		t.Fatalf("payout response missing string id: %s", body)
	}
	ws, ok := r["withdrawals"].([]any)
	if !ok || len(ws) == 0 {
		t.Fatalf("payout response missing withdrawals: %s", body)
	}
	w := ws[0].(map[string]any)
	if _, ok := w["id"].(string); !ok {
		t.Fatalf("withdrawal id should be a string: %s", body)
	}
	if _, ok := w["amount"].(string); !ok {
		t.Fatalf("withdrawal amount should be a string: %s", body)
	}
	if w["status"] != "WAITING" {
		t.Fatalf("withdrawal status should be WAITING, got %v", w["status"])
	}
}

func TestCreatePayoutEchoesUniqueExternalID(t *testing.T) {
	app, _, _ := newTestServer(t)
	code, body := post(t, app, "/v1/payout", `{"withdrawals":[{"address":"TAddr","currency":"trx","amount":200,"unique_external_id":"ext-123"}]}`)
	if code != 200 {
		t.Fatalf("create payout status=%d body=%s", code, body)
	}
	var r map[string]any
	_ = json.Unmarshal(body, &r)
	w := r["withdrawals"].([]any)[0].(map[string]any)
	if w["unique_external_id"] != "ext-123" {
		t.Fatalf("unique_external_id not echoed: %v", w["unique_external_id"])
	}
}

func TestCreatePayoutDedupeOnUniqueExternalID(t *testing.T) {
	app, _, _ := newTestServer(t)
	body1 := `{"withdrawals":[{"address":"TAddr","currency":"trx","amount":200,"unique_external_id":"ext-123"}]}`
	_, b1 := post(t, app, "/v1/payout", body1)
	var r1 map[string]any
	_ = json.Unmarshal(b1, &r1)
	id1 := r1["id"].(string)

	_, b2 := post(t, app, "/v1/payout", body1)
	var r2 map[string]any
	_ = json.Unmarshal(b2, &r2)
	if r2["id"] != id1 {
		t.Fatalf("duplicate payout created a new batch: %v != %v", r2["id"], id1)
	}
}

func TestGetPayoutByBatchID(t *testing.T) {
	app, _, _ := newTestServer(t)
	_, b := post(t, app, "/v1/payout", `{"withdrawals":[{"address":"TAddr","currency":"trx","amount":200}]}`)
	var r map[string]any
	_ = json.Unmarshal(b, &r)
	batchID := r["id"].(string)
	wid := r["withdrawals"].([]any)[0].(map[string]any)["id"].(string)

	// by batch id → the withdrawals array
	code, body := get(t, app, "/v1/payout/"+batchID)
	if code != 200 {
		t.Fatalf("get payout by batch id status=%d body=%s", code, body)
	}
	var arr []map[string]any
	_ = json.Unmarshal(body, &arr)
	if len(arr) != 1 || arr[0]["id"] != wid {
		t.Fatalf("get payout by batch id returned wrong withdrawals: %s", body)
	}

	// by withdrawal id (fallback) → single-element array
	code2, body2 := get(t, app, "/v1/payout/"+wid)
	if code2 != 200 {
		t.Fatalf("get payout by withdrawal id status=%d body=%s", code2, body2)
	}
	var arr2 []map[string]any
	_ = json.Unmarshal(body2, &arr2)
	if len(arr2) != 1 || arr2[0]["id"] != wid {
		t.Fatalf("get payout by withdrawal id returned wrong result: %s", body2)
	}
}

func TestEstimate(t *testing.T) {
	app, _, _ := newTestServer(t)
	code, body := get(t, app, "/v1/estimate?amount=100&currency_from=usd&currency_to=btc")
	if code != 200 {
		t.Fatalf("estimate status=%d", code)
	}
	var e map[string]any
	_ = json.Unmarshal(body, &e)
	if e["currency_to"] != "btc" {
		t.Fatalf("currency_to mismatch: %v", e["currency_to"])
	}
	if e["estimated_amount"].(float64) <= 0 {
		t.Fatalf("estimated_amount should be > 0")
	}
}

func TestCurrenciesOffline(t *testing.T) {
	app, _, _ := newTestServer(t)
	code, body := get(t, app, "/v1/currencies")
	if code != 200 {
		t.Fatalf("currencies status=%d", code)
	}
	var c map[string]any
	_ = json.Unmarshal(body, &c)
	cur, ok := c["currencies"].([]any)
	if !ok || len(cur) == 0 {
		t.Fatalf("expected currencies list")
	}
}

func TestIPNSignatureRoundTrip(t *testing.T) {
	payload := map[string]any{"payment_id": 1, "payment_status": "paid", "order_id": "x"}
	sig, err := SignIPN("test-secret", payload)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	// Recompute over a re-ordered payload — must match (deep-sorted canonicalization)
	reordered := map[string]any{"order_id": "x", "payment_status": "paid", "payment_id": 1}
	sig2, _ := SignIPN("test-secret", reordered)
	if sig != sig2 {
		t.Fatalf("signature not order-independent: %s != %s", sig, sig2)
	}
	// Wrong secret must differ
	sig3, _ := SignIPN("other-secret", payload)
	if sig == sig3 {
		t.Fatalf("signature should differ for wrong secret")
	}
	if len(sig) != 128 {
		t.Fatalf("expected 128 hex chars, got %d", len(sig))
	}
}
