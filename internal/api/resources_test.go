package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/basicallysource/asset-service/internal/grants"
)

// fakeIdentity answers GET /v1/grant like an identity service: each ticket
// holds one resource, for one item or for none.
func fakeIdentity(t *testing.T, tickets map[string][2]string) (*grants.Identity, *atomic.Bool) {
	t.Helper()
	var down atomic.Bool
	identity := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		held, ok := tickets[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
		resource := r.URL.Query().Get("resource")
		if r.URL.Path != "/v1/grant" || !ok || held[0] != resource {
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"error":"no grant"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"resource":"` + resource + `","expires_at":"2030-01-01T00:00:00Z","item":"` + held[1] + `"}`))
	}))
	t.Cleanup(identity.Close)
	return &grants.Identity{URL: identity.URL}, &down
}

func TestAGrantTicketReadsOnlyTheAssetsItsResourceOpens(t *testing.T) {
	h := newHarness(t)
	zip := decode(t, h.upload(t, h.writer, "/v1/assets?namespace=docs&filename=package.zip&visibility=private", "application/zip", "zip bytes")).Key
	other := decode(t, h.upload(t, h.writer, "/v1/assets?namespace=docs&filename=other.zip&visibility=private", "application/zip", "other bytes")).Key
	identity, down := fakeIdentity(t, map[string][2]string{
		"ticket-any":      {"folder-a", ""},
		"ticket-zip":      {"folder-a", zip},
		"ticket-other":    {"folder-a", other},
		"ticket-folder-b": {"folder-b", ""},
	})

	// Without grants configured, a ticket reads nothing.
	if w := h.do(t, http.MethodGet, "/a/"+zip+"?grant=ticket-zip", "", ""); w.Code != http.StatusNotFound {
		t.Fatalf("a ticket without grants configured = %d", w.Code)
	}
	h.server.Grants = identity

	// Binding needs a credential that may write the asset's namespace.
	if w := h.do(t, http.MethodPut, "/v1/resources/folder-a/assets", "", `{"assets":["`+zip+`"]}`); w.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous bind = %d", w.Code)
	}
	if w := h.do(t, http.MethodPut, "/v1/resources/folder-a/assets", h.reader, `{"assets":["`+zip+`"]}`); w.Code != http.StatusNotFound {
		t.Fatalf("a reader's bind = %d", w.Code)
	}
	if w := h.do(t, http.MethodPut, "/v1/resources/bad%20name/assets", h.writer, `{"assets":[]}`); w.Code != http.StatusBadRequest {
		t.Fatalf("a bad resource = %d", w.Code)
	}
	if w := h.do(t, http.MethodPut, "/v1/resources/folder-a/assets", h.writer, `{"assets":["`+zip+`"]}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), zip) {
		t.Fatalf("bind = %d %s", w.Code, w.Body.String())
	}

	// A ticket for the resource and this asset reads it, as a signed URL nothing may keep.
	w := h.do(t, http.MethodGet, "/a/"+zip+"?grant=ticket-zip", "", "")
	if w.Code != http.StatusFound || w.Header().Get("Cache-Control") != "private, no-store" || w.Header().Get("Location") == "" {
		t.Fatalf("ticket-zip = %d %v", w.Code, w.Header())
	}
	// Anything short of that is a missing asset, a grant that names no asset
	// included: that is how identity answers for a browser's long-lived pass.
	for name, target := range map[string]string{
		"no ticket":                 "/a/" + zip + "?grant=",
		"an unknown ticket":         "/a/" + zip + "?grant=forged",
		"a grant naming no asset":   "/a/" + zip + "?grant=ticket-any",
		"a ticket for another item": "/a/" + zip + "?grant=ticket-other",
		"another resource's ticket": "/a/" + zip + "?grant=ticket-folder-b",
		"an unbound asset":          "/a/" + other + "?grant=ticket-other",
	} {
		if w := h.do(t, http.MethodGet, target, "", ""); w.Code != http.StatusNotFound {
			t.Errorf("%s = %d, want 404", name, w.Code)
		}
	}
	if w := h.do(t, http.MethodGet, "/v1/assets/"+zip+"?grant=ticket-zip", "", ""); w.Code != http.StatusUnauthorized {
		t.Errorf("a ticket read a manifest: %d", w.Code)
	}

	// Identity unreachable is not a no.
	down.Store(true)
	if w := h.do(t, http.MethodGet, "/a/"+zip+"?grant=ticket-zip", "", ""); w.Code != http.StatusServiceUnavailable {
		t.Errorf("identity down = %d, want 503", w.Code)
	}
	down.Store(false)

	// Replacing the list unbinds what it leaves out; the reader lists what it may read.
	if w := h.do(t, http.MethodPut, "/v1/resources/folder-a/assets", h.writer, `{"assets":[]}`); w.Code != http.StatusOK {
		t.Fatalf("unbind = %d", w.Code)
	}
	if w := h.do(t, http.MethodGet, "/a/"+zip+"?grant=ticket-zip", "", ""); w.Code != http.StatusNotFound {
		t.Errorf("an unbound asset's ticket = %d", w.Code)
	}
	if w := h.do(t, http.MethodGet, "/v1/resources/folder-a/assets", h.reader, ""); w.Code != http.StatusOK || strings.Contains(w.Body.String(), zip) {
		t.Errorf("list = %d %s", w.Code, w.Body.String())
	}
}
