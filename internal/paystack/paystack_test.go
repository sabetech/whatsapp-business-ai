package paystack

import (
	"context"
	"crypto/hmac"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestInitializeAndVerify(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk_test" {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"status":false,"message":"Invalid key"}`))
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/transaction/initialize":
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			if body["amount"] != float64(1000) || body["currency"] != "GHS" || body["reference"] != "ref1" {
				t.Errorf("body = %v", body)
			}
			w.Write([]byte(`{"status":true,"data":{"authorization_url":"https://checkout.paystack.com/abc"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/transaction/verify/ref1":
			w.Write([]byte(`{"status":true,"data":{"reference":"ref1","status":"success","amount":1000,"currency":"GHS"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"status":false,"message":"Transaction reference not found"}`))
		}
	}))
	defer srv.Close()

	c := NewClient("sk_test", srv.URL)
	url, err := c.Initialize(context.Background(), Checkout{Email: "a@example.com", Amount: 1000, Currency: "GHS", Reference: "ref1"})
	if err != nil || url != "https://checkout.paystack.com/abc" {
		t.Fatalf("Initialize = %q, %v", url, err)
	}
	tx, err := c.Verify(context.Background(), "ref1")
	if err != nil || !tx.Paid() || tx.Amount != 1000 {
		t.Fatalf("Verify = %+v, %v", tx, err)
	}
	if _, err := c.Verify(context.Background(), "nope"); err == nil {
		t.Fatal("want error for unknown reference")
	}
	if _, err := NewClient("wrong", srv.URL).Verify(context.Background(), "ref1"); err == nil {
		t.Fatal("want error for a bad key")
	}
}

func TestValidSignature(t *testing.T) {
	body := []byte(`{"event":"charge.success"}`)
	mac := hmac.New(sha512.New, []byte("sk_test"))
	mac.Write(body)
	sig := hex.EncodeToString(mac.Sum(nil))
	if !ValidSignature(body, sig, "sk_test") {
		t.Fatal("valid signature rejected")
	}
	if ValidSignature(body, sig, "other") || ValidSignature([]byte(`{}`), sig, "sk_test") || ValidSignature(body, "", "sk_test") || ValidSignature(body, sig, "") {
		t.Fatal("invalid signature accepted")
	}
}
