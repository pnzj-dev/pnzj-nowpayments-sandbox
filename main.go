package main

import (
	"encoding/json"
	"fmt"
	"log"
	"math/rand"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/gofiber/fiber/v3"
)

func main() {
	cfg := LoadConfig()
	store, err := NewStore(cfg.DBPath)
	if err != nil {
		log.Fatalf("store: %v", err)
	}
	defer store.Close()

	data := NewDataService(cfg.DataMode, cfg.CurrenciesRefresh)
	stop := make(chan struct{})
	go data.StartRefreshLoop(stop)
	go RunLifecycle(store, cfg, stop)

	app := fiber.New(fiber.Config{
	})

	// simulated latency middleware
	app.Use(func(c fiber.Ctx) error {
		d := cfg.LatencyMin + time.Duration(rand.Int63n(int64(cfg.LatencyMax-cfg.LatencyMin)+1))
		time.Sleep(d)
		return c.Next()
	})

	s := &Server{cfg: cfg, store: store, data: data}

	// Public (no API key): status + auth.
	app.Get("/v1/status", func(c fiber.Ctx) error { return c.JSON(fiber.Map{"message": "OK"}) })
	app.Post("/v1/auth", s.auth)

	// Everything else requires x-api-key.
	api := app.Group("/v1", s.keyAuth)

	api.Get("/currencies", s.currencies)
	api.Get("/full-currencies", func(c fiber.Ctx) error { return rawJSON(c, s.data.snapshot("full")) })
	api.Get("/merchant/coins", func(c fiber.Ctx) error { return rawJSON(c, s.data.snapshot("merchant")) })
	api.Get("/min-amount", s.minAmount)
	api.Get("/estimate", s.estimate)

	api.Post("/payment", s.createPayment)
	api.Get("/payment", s.bearerAuth, s.listPayments) // list is Bearer-protected
	api.Get("/payment/:id", s.getPayment)
	api.Post("/payment/:id/update-merchant-estimate", s.updateEstimate)

	api.Post("/invoice", s.createInvoice)
	api.Post("/invoice-payment", s.createPayment)

	api.Get("/balance", s.bearerAuth, s.balance)

	api.Post("/payout", s.bearerAuth, s.createPayout)
	api.Get("/payout", s.bearerAuth, s.listPayouts)
	api.Get("/payout/fee", s.payoutFee)
	api.Post("/payout/validate-address", s.bearerAuth, s.validateAddress)
	api.Get("/payout-withdrawal/min-amount/:coin", s.bearerAuth, s.minPayoutAmount)
	api.Post("/payout/:id/verify", s.bearerAuth, s.verifyPayout)
	api.Post("/payout/:id/cancel", s.bearerAuth, s.cancelPayout)
	api.Post("/payout/:id/cancel-batch", s.bearerAuth, s.cancelPayout)
	api.Get("/payout/:id", s.bearerAuth, s.getPayout)

	api.Post("/subscriptions", s.createSubscription)
	api.Get("/subscriptions", s.listSubscriptions)
	api.Get("/subscriptions/plans", s.bearerAuth, s.listPlans)
	api.Post("/subscriptions/plans", s.bearerAuth, s.createPlan)
	api.Patch("/subscriptions/plans/:id", s.bearerAuth, s.updatePlan)
	api.Get("/subscriptions/plans/:id", s.bearerAuth, s.getPlan)
	api.Patch("/subscriptions/plans/:id", s.bearerAuth, s.updatePlan)
	api.Get("/subscriptions/:id", s.getSubscription)
	api.Delete("/subscriptions/:id", s.cancelSubscription)
	api.Delete("/subscriptions/:id", s.cancelSubscription)

	api.Post("/sub-partner/balance", s.createSubPartnerAccount)
	api.Get("/sub-partner/balance/:id", s.getSubPartnerBalance)
	api.Get("/sub-partner", s.listSubPartners)
	api.Get("/sub-partner/transfers", s.listTransfers)
	api.Get("/sub-partner/transfer/:id", s.getTransfer)
	api.Post("/sub-partner/transfer", s.bearerAuth, s.createTransfer)
	api.Post("/sub-partner/payment", s.subPartnerOp)
	api.Post("/sub-partner/deposit", s.subPartnerOp)
	api.Post("/sub-partner/write-off", s.subPartnerOp)
	api.Get("/sub-partner/payments", s.bearerAuth, s.listSubPartnerPayments)

	api.Post("/conversion", s.bearerAuth, s.createConversion)
	api.Get("/conversion", s.bearerAuth, s.listConversions)
	api.Get("/conversion/:id", s.bearerAuth, s.getConversion)

	// fiat payouts: minimal catalogs (empty), echo accounts/payouts — all Bearer
	api.Get("/fiat-payouts/providers", s.bearerAuth, func(c fiber.Ctx) error { return c.JSON(fiber.Map{"providers": []any{}}) })
	api.Get("/fiat-payouts/fiat-currencies", s.bearerAuth, func(c fiber.Ctx) error { return c.JSON(fiber.Map{"currencies": []any{}}) })
	api.Get("/fiat-payouts/crypto-currencies", s.bearerAuth, func(c fiber.Ctx) error { return c.JSON(fiber.Map{"currencies": []any{}}) })
	api.Get("/fiat-payouts/payment-methods", s.bearerAuth, func(c fiber.Ctx) error { return c.JSON(fiber.Map{"methods": []any{}}) })
	api.Post("/fiat-payouts/account", s.bearerAuth, func(c fiber.Ctx) error { return c.JSON(fiber.Map{"id": "sandbox-fiat-account"}) })
	api.Get("/fiat-payouts/accounts", s.bearerAuth, func(c fiber.Ctx) error { return c.JSON(fiber.Map{"accounts": []any{}}) })
	api.Post("/fiat-payouts", s.bearerAuth, func(c fiber.Ctx) error { return c.JSON(fiber.Map{"id": "sandbox-fiat-payout", "status": "processing"}) })
	api.Get("/fiat-payouts", s.bearerAuth, func(c fiber.Ctx) error { return c.JSON(fiber.Map{"payouts": []any{}}) })

	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
		<-sig
		close(stop)
		_ = app.Shutdown()
	}()

	log.Printf("pnzj-nowpayments-sandbox listening on :%s (mode=%s)", cfg.Port, cfg.DataMode)
	if err := app.Listen(":" + cfg.Port); err != nil {
		log.Fatal(err)
	}
}

func rawJSON(c fiber.Ctx, raw json.RawMessage) error {
	if len(raw) == 0 {
		return c.JSON(fiber.Map{})
	}
	c.Type("application/json")
	return c.Send(raw)
}

type Server struct {
	cfg   Config
	store *Store
	data  *DataService
}

// ---- auth ----

func (s *Server) auth(c fiber.Ctx) error {
	type creds struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	var in creds
	_ = c.Bind().Body(&in)
	token := signJWT(s.cfg.JWTSecret, time.Now().Add(5*time.Minute).Unix(), in.Email)
	return c.JSON(fiber.Map{"token": token})
}

// ---- reference data ----

func (s *Server) currencies(c fiber.Ctx) error {
	if c.Query("fixed_rate") == "true" {
		return rawJSON(c, s.data.snapshot("fixed_rate"))
	}
	return rawJSON(c, s.data.snapshot("currencies"))
}

func (s *Server) minAmount(c fiber.Ctx) error {
	from := c.Query("currency_from")
	to := c.Query("currency_to")
	min, _ := s.data.SimulateQuote(from, to, 0)
	return c.JSON(fiber.Map{
		"currency_from": from, "currency_to": to, "min_amount": min,
		"fiat_equivalent": min * usdRate(s.data.rates, from),
	})
}

func (s *Server) estimate(c fiber.Ctx) error {
	from := c.Query("currency_from")
	to := c.Query("currency_to")
	amount := parseFloat(c.Query("amount"))
	_, estimated := s.data.SimulateQuote(from, to, amount)
	return c.JSON(fiber.Map{
		"currency_from": from, "currency_to": to,
		"amount_from": amount, "estimated_amount": estimated,
	})
}

// ---- payments ----

func (s *Server) createPayment(c fiber.Ctx) error {
	var in map[string]any
	_ = c.Bind().Body(&in)
	seq := s.store.NextID("payment")
	now := time.Now().UTC().Format(time.RFC3339)
	expire := time.Now().UTC().Add(24 * time.Hour).Format(time.RFC3339)
	payCurrency := str(in["pay_currency"], "btc")
	priceAmount := num(in["price_amount"])
	_, payAmount := s.data.SimulateQuote(str(in["price_currency"], "usd"), payCurrency, priceAmount)

	invoiceID := str(in["invoice_id"], "")
	if invoiceID == "" {
		invoiceID = str(in["iid"], "")
	}
	purchaseID := str(in["purchase_id"], "")
	if purchaseID == "" {
		purchaseID = itoa64(LargeID(parseInt64(s.store.NextID("purchase"))))
	}
	ptype := str(in["type"], "")
	if ptype == "" {
		if invoiceID != "" {
			ptype = "invoice"
		} else {
			ptype = "standard"
		}
	}

	p := Payment{
		PaymentID:              LargeID(parseInt64(seq)),
		InvoiceID:              strPtr(invoiceID),
		PaymentStatus:          "waiting",
		PayAddress:             Address(payCurrency),
		PayinExtraID:           "",
		PriceAmount:            priceAmount,
		PriceCurrency:          str(in["price_currency"], "usd"),
		PayAmount:              payAmount,
		ActuallyPaid:           0,
		PayCurrency:            payCurrency,
		OrderID:                str(in["order_id"], ""),
		OrderDescription:       str(in["order_description"], ""),
		PurchaseID:             strPtr(purchaseID),
		IPNCallbackURL:         str(in["ipn_callback_url"], ""),
		CreatedAt:              now,
		UpdatedAt:              now,
		ValidUntil:             strPtr(expire),
		ExpirationEstimateDate: expire,
		SmartContract:          "",
		Network:                Network(payCurrency),
		NetworkPrecision:       8,
		Type:                   strPtr(ptype),
	}
	_ = s.store.Put("payment", itoa64(p.PaymentID), p)
	return c.JSON(p)
}

func (s *Server) getPayment(c fiber.Ctx) error {
	var p Payment
	if !s.store.Get("payment", c.Params("id"), &p) {
		return c.Status(404).JSON(fiber.Map{"message": "Payment not found"})
	}
	return c.JSON(p)
}

func (s *Server) listPayments(c fiber.Ctx) error {
	items := []json.RawMessage{}
	for _, raw := range s.store.List("payment") {
		items = append(items, raw)
	}
	return c.JSON(fiber.Map{"data": rawSlice(items), "limit": len(items), "page": 0, "pagesCount": 1, "total": len(items)})
}

func (s *Server) updateEstimate(c fiber.Ctx) error {
	var p Payment
	if !s.store.Get("payment", c.Params("id"), &p) {
		return c.Status(404).JSON(fiber.Map{"message": "Payment not found"})
	}
	p.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	_ = s.store.Put("payment", c.Params("id"), p)
	return c.JSON(p)
}

func (s *Server) createInvoice(c fiber.Ctx) error {
	var in map[string]any
	_ = c.Bind().Body(&in)
	seq := s.store.NextID("invoice")
	token := TokenID()
	now := time.Now().UTC().Format(time.RFC3339)
	inv := fiber.Map{
		"id":                   LargeID(parseInt64(seq)),
		"token_id":             token,
		"order_id":             str(in["order_id"], ""),
		"order_description":    str(in["order_description"], ""),
		"price_amount":         num(in["price_amount"]),
		"price_currency":       str(in["price_currency"], "usd"),
		"pay_currency":         str(in["pay_currency"], "btc"),
		"ipn_callback_url":     str(in["ipn_callback_url"], ""),
		"invoice_url":          fmt.Sprintf("%s/payment/?iid=%s", s.cfg.BaseURL, token),
		"success_url":          str(in["success_url"], ""),
		"cancel_url":           str(in["cancel_url"], ""),
		"partially_paid_url":   str(in["partially_paid_url"], ""),
		"payout_currency":      str(in["payout_currency"], ""),
		"is_fixed_rate":        in["is_fixed_rate"] == true,
		"is_fee_paid_by_user":  in["is_fee_paid_by_user"] == true,
		"created_at":           now,
		"updated_at":           now,
	}
	_ = s.store.Put("invoice", itoa64(inv["id"].(int64)), inv)
	return c.Status(201).JSON(inv)
}

func (s *Server) balance(c fiber.Ctx) error {
	return c.JSON(fiber.Map{
		"balance": map[string]any{"btc": 1.0, "usdttrc20": 1000.0},
	})
}

// ---- payouts ----

// payouts returns all stored payouts.
func (s *Server) payouts() []Payout {
	out := []Payout{}
	for _, raw := range s.store.List("payout") {
		var p Payout
		if jsonUnmarshal(raw, &p) == nil {
			out = append(out, p)
		}
	}
	return out
}

func (s *Server) createPayout(c fiber.Ctx) error {
	var in struct {
		Withdrawals []struct {
			Address           string  `json:"address"`
			Currency          string  `json:"currency"`
			Amount            float64 `json:"amount"`
			ExtraID           string  `json:"extra_id"`
			UniqueExternalID  string  `json:"unique_external_id"`
			PayoutDescription string  `json:"payout_description"`
		} `json:"withdrawals"`
		IPNCallbackURL    string `json:"ipn_callback_url"`
		PayoutDescription string `json:"payout_description"`
	}
	_ = c.Bind().Body(&in)

	// Idempotency: if any withdrawal repeats an existing unique_external_id,
	// return that batch instead of creating a duplicate (prevents paying twice).
	for _, w := range in.Withdrawals {
		if w.UniqueExternalID == "" {
			continue
		}
		if existing, ok := s.findPayoutByExternalID(w.UniqueExternalID); ok {
			return c.JSON(fiber.Map{"id": existing.BatchWithdrawalID, "withdrawals": s.payoutsByBatch(existing.BatchWithdrawalID)})
		}
	}

	now := time.Now().UTC().Format(time.RFC3339)
	batchID := itoa64(LargeID(parseInt64(s.store.NextID("payout"))))

	withdrawals := []Payout{}
	for _, w := range in.Withdrawals {
		p := Payout{
			ID:                itoa64(LargeID(parseInt64(s.store.NextID("payout-id")))),
			BatchWithdrawalID: batchID,
			Status:            "WAITING",
			Currency:          w.Currency,
			Amount:            fstr(w.Amount),
			Address:           w.Address,
			ExtraID:           strPtr(w.ExtraID),
			UniqueExternalID:  strPtr(w.UniqueExternalID),
			PayoutDescription: strPtr(str(w.PayoutDescription, in.PayoutDescription)),
			IPNCallbackURL:    in.IPNCallbackURL,
			CreatedAt:         now,
		}
		_ = s.store.Put("payout", p.ID, p)
		withdrawals = append(withdrawals, p)
	}
	return c.JSON(fiber.Map{"id": batchID, "withdrawals": withdrawals})
}

// findPayoutByExternalID returns the payout with the given unique_external_id.
func (s *Server) findPayoutByExternalID(id string) (Payout, bool) {
	for _, p := range s.payouts() {
		if p.UniqueExternalID != nil && *p.UniqueExternalID == id {
			return p, true
		}
	}
	return Payout{}, false
}

// payoutsByBatch returns all withdrawals belonging to a batch id.
func (s *Server) payoutsByBatch(batchID string) []Payout {
	out := []Payout{}
	for _, p := range s.payouts() {
		if p.BatchWithdrawalID == batchID {
			out = append(out, p)
		}
	}
	return out
}

func (s *Server) verifyPayout(c fiber.Ctx) error {
	id := c.Params("id")
	var in struct {
		VerificationCode string `json:"verification_code"`
	}
	_ = c.Bind().Body(&in)

	if s.cfg.TOTPSecret == "" {
		return c.Status(400).JSON(fiber.Map{"message": "2FA not configured on this sandbox"})
	}
	if !validateTotpCode(s.cfg.TOTPSecret, in.VerificationCode) {
		return c.Status(401).JSON(fiber.Map{"message": "Invalid verification code"})
	}

	updated := false
	for _, p := range s.payouts() {
		if p.BatchWithdrawalID == id || p.ID == id {
			p.Status = "CREATING"
			p.UpdatedAt = strPtr(time.Now().UTC().Format(time.RFC3339))
			_ = s.store.Put("payout", p.ID, p)
			updated = true
		}
	}
	if !updated {
		return c.Status(404).JSON(fiber.Map{"message": "Payout not found"})
	}
	return c.JSON(fiber.Map{"batch_withdrawal_id": id, "status": "CREATING", "verified": true})
}

func (s *Server) getPayout(c fiber.Ctx) error {
	id := c.Params("id")
	// Primary: the batch id from the create response → all its withdrawals.
	if batch := s.payoutsByBatch(id); len(batch) > 0 {
		return c.JSON(batch)
	}
	// Fallback: accept a withdrawal id → that single withdrawal.
	var p Payout
	if s.store.Get("payout", id, &p) {
		return c.JSON([]Payout{p})
	}
	return c.Status(404).JSON(fiber.Map{"message": "Payout not found"})
}

func (s *Server) listPayouts(c fiber.Ctx) error {
	return c.JSON(fiber.Map{"payouts": s.payouts()})
}

func (s *Server) payoutFee(c fiber.Ctx) error {
	return c.JSON(fiber.Map{"currency": c.Query("currency"), "fee": 0.0001})
}

func (s *Server) validateAddress(c fiber.Ctx) error {
	var in struct {
		Address  string `json:"address"`
		Currency string `json:"currency"`
	}
	_ = c.Bind().Body(&in)
	return c.JSON(fiber.Map{"address": in.Address, "currency": in.Currency, "valid": true})
}

func (s *Server) minPayoutAmount(c fiber.Ctx) error {
	return c.JSON(fiber.Map{"currency": c.Params("coin"), "min_amount": 0.0005})
}

func (s *Server) cancelPayout(c fiber.Ctx) error {
	id := c.Params("id")
	updated := false
	for _, p := range s.payouts() {
		if p.BatchWithdrawalID == id || p.ID == id {
			p.Status = "CANCELLED"
			p.UpdatedAt = strPtr(time.Now().UTC().Format(time.RFC3339))
			_ = s.store.Put("payout", p.ID, p)
			updated = true
		}
	}
	if !updated {
		return c.Status(404).JSON(fiber.Map{"message": "Payout not found"})
	}
	return c.JSON(fiber.Map{"batch_withdrawal_id": id, "status": "CANCELLED"})
}

// ---- subscriptions ----

func (s *Server) createSubscription(c fiber.Ctx) error {
	var in map[string]any
	_ = c.Bind().Body(&in)
	id := s.store.NextID("subscription")
	sub := fiber.Map{
		"id": id, "subscription_id": id, "status": "ACTIVE",
		"customer_id": str(in["customer_id"], ""), "plan_id": str(in["plan_id"], ""),
		"plan_name": str(in["plan_name"], ""), "period": str(in["period"], "monthly"),
		"price_amount": num(in["price_amount"]), "price_currency": str(in["price_currency"], "usd"),
	}
	_ = s.store.Put("subscription", id, sub)
	return c.JSON(sub)
}

func (s *Server) getSubscription(c fiber.Ctx) error {
	var sub fiber.Map
	if !s.store.Get("subscription", c.Params("id"), &sub) {
		return c.Status(404).JSON(fiber.Map{"message": "Subscription not found"})
	}
	return c.JSON(sub)
}

func (s *Server) listSubscriptions(c fiber.Ctx) error {
	return c.JSON(fiber.Map{"result": rawSlice(s.store.List("subscription"))})
}

func (s *Server) cancelSubscription(c fiber.Ctx) error {
	var sub map[string]any
	if !s.store.Get("subscription", c.Params("id"), &sub) {
		return c.Status(404).JSON(fiber.Map{"message": "Subscription not found"})
	}
	sub["status"] = "CANCELLED"
	_ = s.store.Put("subscription", c.Params("id"), sub)
	return c.JSON(sub)
}

func (s *Server) createPlan(c fiber.Ctx) error {
	var in map[string]any
	_ = c.Bind().Body(&in)
	id := s.store.NextID("plan")
	plan := fiber.Map{"id": id, "title": str(in["plan_name"], "Sandbox Plan"), "interval_day": "30"}
	_ = s.store.Put("plan", id, plan)
	return c.JSON(plan)
}

func (s *Server) updatePlan(c fiber.Ctx) error {
	var in map[string]any
	_ = c.Bind().Body(&in)
	plan := fiber.Map{"id": c.Params("id"), "title": str(in["plan_name"], "Sandbox Plan"), "interval_day": "30"}
	_ = s.store.Put("plan", c.Params("id"), plan)
	return c.JSON(plan)
}

func (s *Server) getPlan(c fiber.Ctx) error {
	var plan map[string]any
	if !s.store.Get("plan", c.Params("id"), &plan) {
		return c.Status(404).JSON(fiber.Map{"message": "Plan not found"})
	}
	return c.JSON(plan)
}

func (s *Server) listPlans(c fiber.Ctx) error {
	return c.JSON(fiber.Map{"result": rawSlice(s.store.List("plan"))})
}

// ---- sub-partner (custody) ----

func (s *Server) createSubPartnerAccount(c fiber.Ctx) error {
	var in map[string]any
	_ = c.Bind().Body(&in)
	id := str(in["id"], s.store.NextID("subpartner"))
	_ = s.store.Put("subpartner", id, fiber.Map{"id": id, "balance": map[string]any{"usdttrc20": 1000.0}})
	return c.JSON(fiber.Map{"id": id})
}

func (s *Server) getSubPartnerBalance(c fiber.Ctx) error {
	var acct map[string]any
	if !s.store.Get("subpartner", c.Params("id"), &acct) {
		return c.Status(404).JSON(fiber.Map{"message": "Account not found"})
	}
	return c.JSON(acct)
}

func (s *Server) listSubPartners(c fiber.Ctx) error {
	return c.JSON(fiber.Map{"result": rawSlice(s.store.List("subpartner"))})
}

func (s *Server) listTransfers(c fiber.Ctx) error { return c.JSON(fiber.Map{"result": []any{}}) }
func (s *Server) getTransfer(c fiber.Ctx) error {
	return c.JSON(fiber.Map{"id": c.Params("id"), "status": "COMPLETED"})
}
func (s *Server) createTransfer(c fiber.Ctx) error {
	id := s.store.NextID("transfer")
	_ = s.store.Put("transfer", id, fiber.Map{"id": id, "status": "COMPLETED"})
	return c.JSON(fiber.Map{"id": id, "status": "COMPLETED"})
}
func (s *Server) subPartnerOp(c fiber.Ctx) error {
	id := s.store.NextID("subpartner-op")
	return c.JSON(fiber.Map{"id": id, "status": "COMPLETED"})
}
func (s *Server) listSubPartnerPayments(c fiber.Ctx) error {
	return c.JSON(fiber.Map{"result": []any{}})
}

// ---- conversions ----

func (s *Server) createConversion(c fiber.Ctx) error {
	var in map[string]any
	_ = c.Bind().Body(&in)
	id := s.store.NextID("conversion")
	conv := fiber.Map{
		"id": id, "status": "finished",
		"from_currency": str(in["from_currency"], "btc"), "to_currency": str(in["to_currency"], "usdttrc20"),
		"amount": num(in["amount"]),
	}
	_ = s.store.Put("conversion", id, conv)
	return c.JSON(conv)
}

func (s *Server) getConversion(c fiber.Ctx) error {
	var conv map[string]any
	if !s.store.Get("conversion", c.Params("id"), &conv) {
		return c.Status(404).JSON(fiber.Map{"message": "Conversion not found"})
	}
	return c.JSON(conv)
}

func (s *Server) listConversions(c fiber.Ctx) error {
	return c.JSON(fiber.Map{"result": rawSlice(s.store.List("conversion")), "count": 0})
}

// ---- helpers ----

func str(v any, def string) string {
	if s, ok := v.(string); ok && s != "" {
		return s
	}
	return def
}

// strPtr returns a *string for a non-empty value, else nil (marshals to null).
func strPtr(v any) *string {
	if s, ok := v.(string); ok && s != "" {
		return &s
	}
	return nil
}

// fstr formats a float as a minimal decimal string (payout amounts are strings).
func fstr(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

func num(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case json.Number:
		f, _ := x.Float64()
		return f
	}
	return 0
}

func parseInt64(s string) int64 {
	var n int64
	fmt.Sscanf(s, "%d", &n)
	return n
}

func parseFloat(s string) float64 {
	var f float64
	fmt.Sscanf(s, "%f", &f)
	return f
}

func coinCode(v any) string {
	c := str(v, "btc")
	if len(c) > 6 {
		c = c[:6]
	}
	return c
}

func rawSlice(items []json.RawMessage) []json.RawMessage {
	if items == nil {
		return []json.RawMessage{}
	}
	return items
}
