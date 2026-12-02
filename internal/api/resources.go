package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"time"

	"github.com/basicallysource/asset-service/internal/auth"
	"github.com/basicallysource/asset-service/internal/catalog"
	"github.com/basicallysource/asset-service/internal/grants"
	"github.com/basicallysource/asset-service/internal/httpx"
)

// Resources: assets another service opens to browsers it granted something,
// through an identity service's access codes (internal/grants). The service
// that owns the resource binds the assets it may write; a browser it sends to
// /a/KEY?grant=TICKET is served the asset when identity says the ticket holds a
// resource the asset is bound to and was minted for that asset. Anything short
// of that is the 404 a missing asset gets: a ticket that names no asset, or a
// longer-lived credential identity would also vouch for, opens nothing here.

const maxResourceAssets = 1000

var resourcePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

// putResourceAssets makes the listed assets the resource's, within the
// namespaces the caller may write: every listed asset must be one it may
// write, and bound assets in its namespaces that are not listed are unbound.
// Bindings in other namespaces are left alone.
func (s *Server) putResourceAssets(w http.ResponseWriter, r *http.Request) {
	principal, resource, ok := s.resourceCaller(w, r)
	if !ok {
		return
	}
	var body struct {
		Assets []string `json:"assets"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&body) != nil || decoder.Decode(new(any)) != io.EOF || len(body.Assets) > maxResourceAssets {
		httpx.Error(w, http.StatusBadRequest, httpx.CodeBadRequest, `send {"assets": [keys]}, at most 1000`)
		return
	}
	keep := map[string]bool{}
	var add []catalog.ResourceAsset
	for _, key := range body.Assets {
		asset, err := s.Assets.Get(r.Context(), key)
		if err != nil || !principal.Can(auth.ActionWrite, asset.Namespace) {
			httpx.Error(w, http.StatusNotFound, httpx.CodeNotFound, "no such asset: "+key)
			return
		}
		keep[key] = true
		add = append(add, catalog.ResourceAsset{Key: key, Namespace: asset.Namespace})
	}
	bound, err := s.Catalog.ResourceAssets(r.Context(), resource)
	if err != nil {
		s.writeAssetError(w, r, err)
		return
	}
	var remove []string
	for _, a := range bound {
		if !keep[a.Key] && principal.Can(auth.ActionWrite, a.Namespace) {
			remove = append(remove, a.Key)
		}
	}
	if err := s.Catalog.ReplaceResourceAssets(r.Context(), resource, add, remove, time.Now()); err != nil {
		s.writeAssetError(w, r, err)
		return
	}
	s.writeResourceAssets(w, r, principal, resource)
}

// getResourceAssets lists the resource's assets the caller may read.
func (s *Server) getResourceAssets(w http.ResponseWriter, r *http.Request) {
	if principal, resource, ok := s.resourceCaller(w, r); ok {
		s.writeResourceAssets(w, r, principal, resource)
	}
}

func (s *Server) resourceCaller(w http.ResponseWriter, r *http.Request) (*auth.Principal, string, bool) {
	principal := auth.From(r.Context())
	if principal == nil {
		httpx.Error(w, http.StatusUnauthorized, httpx.CodeUnauthorized, "authentication required")
		return nil, "", false
	}
	resource := r.PathValue("resource")
	if !resourcePattern.MatchString(resource) {
		httpx.Error(w, http.StatusBadRequest, httpx.CodeBadRequest, "a resource is 1 to 128 letters, digits, dots, colons, underscores or hyphens")
		return nil, "", false
	}
	return principal, resource, true
}

func (s *Server) writeResourceAssets(w http.ResponseWriter, r *http.Request, principal *auth.Principal, resource string) {
	bound, err := s.Catalog.ResourceAssets(r.Context(), resource)
	if err != nil {
		s.writeAssetError(w, r, err)
		return
	}
	keys := []string{}
	for _, a := range bound {
		if principal.Can(auth.ActionRead, a.Namespace) || principal.Can(auth.ActionWrite, a.Namespace) {
			keys = append(keys, a.Key)
		}
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"resource": resource, "assets": keys})
}

// granted is readable for a browser a resource's service sent here with a
// ticket for this one asset. A public asset needs none.
func (s *Server) granted(w http.ResponseWriter, r *http.Request) (catalog.Asset, bool) {
	key, ticket := r.PathValue("key"), r.URL.Query().Get("grant")
	asset, err := s.Assets.Get(r.Context(), key)
	if err != nil {
		s.writeAssetError(w, r, err)
		return catalog.Asset{}, false
	}
	if asset.Visibility == catalog.VisibilityPublic {
		return asset, true
	}
	if s.Grants != nil && ticket != "" && len(ticket) <= 256 {
		resources, err := s.Catalog.ResourcesOf(r.Context(), key)
		if err != nil {
			s.writeAssetError(w, r, err)
			return catalog.Asset{}, false
		}
		for _, resource := range resources {
			item, err := s.Grants.Check(r.Context(), ticket, resource)
			if err == nil && item == key {
				return asset, true
			}
			if err != nil && !errors.Is(err, grants.ErrNoGrant) {
				httpx.Error(w, http.StatusServiceUnavailable, httpx.CodeUnavailable, "grants cannot be checked now; try again")
				return catalog.Asset{}, false
			}
		}
	}
	httpx.Error(w, http.StatusNotFound, httpx.CodeNotFound, "no such asset")
	return catalog.Asset{}, false
}
