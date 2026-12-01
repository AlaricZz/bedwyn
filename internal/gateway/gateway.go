package gateway

import (
	"crypto/sha256"
	"errors"
	"net/http"
	"strings"
)

type Config struct {
	AdminToken  string
	Clients     map[string]string
	UpstreamURL string
	CatalogFile string
}
type Gateway struct {
	http.Handler
	catalog   *catalog
	transport *http.Transport
}

func New(cfg Config) (*Gateway, error) {
	if _, err := baseURL(cfg.UpstreamURL); err != nil {
		return nil, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = 64
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	g := &Gateway{transport: transport}
	// Hash bearer headers once at startup; the request path uses a constant-size key.
	identities := map[[32]byte]string{}
	register := func(token, subject string) error {
		if strings.TrimSpace(token) == "" {
			return errors.New("configure a nonblank token for each identity")
		}
		key := sha256.Sum256([]byte("Bearer " + token))
		if _, exists := identities[key]; exists {
			return errors.New("each identity needs a distinct token")
		}
		identities[key] = subject
		return nil
	}
	if len(cfg.Clients) == 0 {
		return nil, errors.New("set at least one BEDWYN_CLIENTS_<NAME> token")
	}
	if err := register(cfg.AdminToken, ""); err != nil {
		return nil, err
	}
	for name, token := range cfg.Clients {
		if strings.TrimSpace(name) == "" {
			return nil, errors.New("empty service name")
		}
		if err := register(token, name); err != nil {
			return nil, err
		}
	}
	c, err := openCatalog(cfg, client)
	if err != nil {
		return nil, err
	}
	g.catalog = c
	admin := c.admin()
	g.Handler = http.NewCrossOriginProtection().Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		subject, known := identities[sha256.Sum256([]byte(r.Header.Get("Authorization")))]
		if !known {
			w.Header().Set("WWW-Authenticate", "Bearer")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if subject == "" {
			if r.URL.Path == "/mcp" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			admin.ServeHTTP(w, r)
			return
		}
		if r.URL.Path != "/mcp" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		c.live.Load().handlers[subject].ServeHTTP(w, r)
	}))
	return g, nil
}

func (g *Gateway) Close() error {
	g.transport.CloseIdleConnections()
	return g.catalog.close()
}
