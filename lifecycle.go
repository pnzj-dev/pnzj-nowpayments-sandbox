package main

import (
	"encoding/json"
	"log"
	"time"
)

// Fee is the nested fee breakdown in payment IPN payloads.
type Fee struct {
	Currency      string  `json:"currency"`
	DepositFee    float64 `json:"depositFee"`
	WithdrawalFee float64 `json:"withdrawalFee"`
	ServiceFee    float64 `json:"serviceFee"`
}

// Payment mirrors the NOWPayments payment shape (Postman collection).
type Payment struct {
	PaymentID              int64    `json:"payment_id"`
	InvoiceID              *string  `json:"invoice_id"`
	PaymentStatus          string   `json:"payment_status"`
	PayAddress             string   `json:"pay_address"`
	PayinExtraID           string   `json:"payin_extra_id"`
	PriceAmount            float64  `json:"price_amount"`
	PriceCurrency          string   `json:"price_currency"`
	PayAmount              float64  `json:"pay_amount"`
	ActuallyPaid           float64  `json:"actually_paid"`
	ActuallyPaidAtFiat     float64  `json:"actually_paid_at_fiat"`
	PayCurrency            string   `json:"pay_currency"`
	OrderID                string   `json:"order_id"`
	OrderDescription       string   `json:"order_description"`
	PurchaseID             *string  `json:"purchase_id"`
	OutcomeAmount          *float64 `json:"outcome_amount"`
	OutcomeCurrency        *string  `json:"outcome_currency"`
	IPNCallbackURL         string   `json:"ipn_callback_url"`
	CreatedAt              string   `json:"created_at"`
	UpdatedAt              string   `json:"updated_at"`
	ValidUntil             *string  `json:"valid_until"`
	ExpirationEstimateDate string   `json:"expiration_estimate_date"`
	AmountReceived         *float64 `json:"amount_received"`
	SmartContract          string   `json:"smart_contract"`
	Network                string   `json:"network"`
	NetworkPrecision       int      `json:"network_precision"`
	TimeLimit              *string  `json:"time_limit"`
	BurningPercent         *string  `json:"burning_percent"`
	Type                   *string  `json:"type"`
	ParentPaymentID        *string  `json:"parent_payment_id"`
	PaymentExtraIDs        []any    `json:"payment_extra_ids"`
	PayoutHash             *string  `json:"payout_hash"`
	PayinHash              *string  `json:"payin_hash"`
	Fee                    *Fee     `json:"fee"`
}

// Payout mirrors the NOWPayments withdrawal shape (Postman collection): ids and
// amount are strings, status is UPPERCASE.
type Payout struct {
	ID                string  `json:"id"`
	BatchWithdrawalID string  `json:"batch_withdrawal_id"`
	Status            string  `json:"status"`
	Error             *string `json:"error"`
	Currency          string  `json:"currency"`
	Amount            string  `json:"amount"`
	Address           string  `json:"address"`
	Fee               *string `json:"fee"`
	ExtraID           *string `json:"extra_id"`
	Hash              *string `json:"hash"`
	IPNCallbackURL    string  `json:"ipn_callback_url"`
	PayoutDescription *string `json:"payout_description"`
	IsRequestPayouts  bool    `json:"is_request_payouts"`
	UniqueExternalID  *string `json:"unique_external_id"`
	CreatedAt         string  `json:"created_at"`
	RequestedAt       *string `json:"requested_at"`
	UpdatedAt         *string `json:"updated_at"`
}

// RunLifecycle advances payments waiting -> confirming -> confirmed -> sending ->
// finished and payouts CREATING -> SENDING -> FINISHED, firing signed webhooks.
func RunLifecycle(store *Store, cfg Config, stop <-chan struct{}) {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			advancePayments(store, cfg)
			advancePayouts(store, cfg)
		case <-stop:
			return
		}
	}
}

// toMap round-trips a struct through JSON so nested values (e.g. fee) become
// maps, which keeps the deep-sorted IPN signature consistent.
func toMap(v any) map[string]any {
	b, err := json.Marshal(v)
	if err != nil {
		return map[string]any{}
	}
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return m
}

func advancePayments(store *Store, cfg Config) {
	for _, raw := range store.List("payment") {
		var p Payment
		if err := jsonUnmarshal(raw, &p); err != nil {
			continue
		}
		created, err := time.Parse(time.RFC3339, p.CreatedAt)
		if err != nil {
			continue
		}
		age := time.Since(created)
		next := p.PaymentStatus
		switch p.PaymentStatus {
		case "waiting":
			if age >= cfg.AutoPayAfter {
				next = "finished"
			} else if age >= 3*cfg.AutoPayAfter/4 {
				next = "sending"
			} else if age >= cfg.AutoPayAfter/2 {
				next = "confirmed"
			} else if age >= cfg.AutoPayAfter/4 {
				next = "confirming"
			}
		case "confirming":
			if age >= cfg.AutoPayAfter/2 {
				next = "confirmed"
			}
		case "confirmed":
			if age >= 3*cfg.AutoPayAfter/4 {
				next = "sending"
			}
		case "sending":
			if age >= cfg.AutoPayAfter {
				next = "finished"
			}
		}
		if next != p.PaymentStatus {
			p.PaymentStatus = next
			p.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			if next == "finished" {
				p.ActuallyPaid = p.PayAmount
				outcome := p.PayAmount
				p.OutcomeAmount = &outcome
				p.AmountReceived = &outcome
				oc := p.PayCurrency
				p.OutcomeCurrency = &oc
				p.Fee = &Fee{Currency: p.PayCurrency}
				ph := "hash"
				p.PayoutHash = &ph
				p.PayinHash = &ph
			}
			_ = store.Put("payment", itoa64(p.PaymentID), p)
			if p.IPNCallbackURL != "" {
				go func(pay Payment, st string) {
					payload := toMap(pay)
					payload["payment_status"] = st
					if _, err := SendIPN(cfg.IPNSecret, pay.IPNCallbackURL, payload); err != nil {
						log.Printf("ipn send failed: %v", err)
					}
				}(p, next)
			}
		}
	}
}

func advancePayouts(store *Store, cfg Config) {
	for _, raw := range store.List("payout") {
		var p Payout
		if err := jsonUnmarshal(raw, &p); err != nil {
			continue
		}
		created, err := time.Parse(time.RFC3339, p.CreatedAt)
		if err != nil {
			continue
		}
		next := p.Status
		age := time.Since(created)
		switch p.Status {
		case "CREATING":
			if age >= cfg.PayoutFinishAfter {
				next = "FINISHED"
			} else if age >= cfg.PayoutFinishAfter/2 {
				next = "SENDING"
			}
		case "SENDING":
			if age >= cfg.PayoutFinishAfter {
				next = "FINISHED"
			}
		}
		if next != p.Status {
			p.Status = next
			p.UpdatedAt = strPtr(time.Now().UTC().Format(time.RFC3339))
			if next == "SENDING" || next == "FINISHED" {
				if p.Hash == nil {
					h := TxHash(p.Currency)
					p.Hash = &h
				}
			}
			_ = store.Put("payout", p.ID, p)
			if p.IPNCallbackURL != "" {
				go func(po Payout, st string) {
					payload := toMap(po)
					payload["status"] = st
					_, _ = SendIPN(cfg.IPNSecret, po.IPNCallbackURL, payload)
				}(p, next)
			}
		}
	}
}
