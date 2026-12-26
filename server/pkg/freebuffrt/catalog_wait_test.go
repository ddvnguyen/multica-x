package freebuffrt

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

func catalogStream(t *testing.T, ids ...string) *Client {
	return fakeOrchestrator(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "text/event-stream")
		for _, id := range ids {
			_, _ = w.Write([]byte(`data: {"type":"state","snapshot":{"freebuff":{"models":[{"id":"` + id + `"}]}}}` + "\n\n"))
			w.(http.Flusher).Flush()
		}
		<-r.Context().Done() // the real stream stays open
	})
}

func TestModelCatalogWaitsForLateModel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := catalogStream(t, "static", "m-1").ModelCatalog(ctx, "m-1"); err != nil {
		t.Fatal(err)
	}
}

func TestModelCatalogTimeoutNamesModelAndLastList(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, err := catalogStream(t, "static").ModelCatalog(ctx, "m-1")
	if err == nil || !strings.Contains(err.Error(), "m-1") || !strings.Contains(err.Error(), "static") {
		t.Fatalf("got %v", err)
	}
}
