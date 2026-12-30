package dns

import (
	"context"
	"strings"
	"testing"
)

// A webhook's address is its secret: an error says which host did not answer,
// not the path that lets anybody call it.
func TestWebhookErrorsKeepTheURL(t *testing.T) {
	w, err := newWebhook("http://127.0.0.1:1/hooks/SECRET-PATH-TOKEN s3cr3t", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = w.call(context.Background(), WebhookRequest{Action: "zones"})
	if err == nil {
		t.Fatal("answered by nobody")
	}
	if strings.Contains(err.Error(), "SECRET") || !strings.Contains(err.Error(), "127.0.0.1:1") {
		t.Errorf("the error: %v", err)
	}
}
