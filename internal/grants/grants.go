// Package grants asks an identity service whether a ticket a browser carries
// holds a resource. A resource is something another service protects with
// access codes (a shared folder, say); the identity service holds which
// browsers were granted it, and the resource's own service hands a browser a
// short-lived ticket for it when it sends the browser here for a file. The
// identity service's GET /v1/grant?resource=ID, with the ticket as the bearer,
// answers 200 while the ticket holds the resource and 404 for anything else.
//
// Nothing here stores a ticket or an answer: every read asks again, so a grant
// that ends ends here on the next request.
package grants

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// ErrNoGrant is every answer but yes: the ticket is unknown, expired, for
// another resource, or its grant has ended.
var ErrNoGrant = errors.New("grants: no grant")

const timeout = 10 * time.Second

// Identity is the identity service to ask, by its origin.
type Identity struct {
	URL    string
	Client *http.Client
}

// Check reports whether ticket holds resource now, and the item the ticket
// was minted for, empty when it names none. Callers serve only the item.
func (i *Identity) Check(ctx context.Context, ticket, resource string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, i.URL+"/v1/grant?resource="+url.QueryEscape(resource), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+ticket)
	client := i.Client
	if client == nil {
		client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("grants: ask identity: %w", err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		var answer struct {
			Resource string `json:"resource"`
			Item     string `json:"item"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&answer); err != nil || answer.Resource != resource {
			return "", fmt.Errorf("grants: identity's answer is not a grant for %s", resource)
		}
		return answer.Item, nil
	case http.StatusNotFound:
		return "", ErrNoGrant
	default:
		return "", fmt.Errorf("grants: identity answered %d", resp.StatusCode)
	}
}
