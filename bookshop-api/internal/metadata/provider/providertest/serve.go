package providertest

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sync"
)

// Route is one recorded answer. A request matches when the method and path
// are equal and every Query pair is present with that value (other parameters
// are ignored, so a key= or paging parameter need not be listed).
type Route struct {
	Method string            // "" means GET
	Path   string            // exact URL path, e.g. "/isbn/9780140328721.json"
	Query  map[string]string // required query parameters
	Status int               // 0 means 200
	Header map[string]string // response headers; Content-Type defaults to application/json
	Body   []byte            // response body
	File   string            // fixture path read at NewServer time; wins over Body
}

// Request is what the server saw, for assertions (User-Agent, key, query).
type Request struct {
	Method    string
	URL       url.URL // path and query as received
	UserAgent string
	Header    http.Header
}

// Server replays Routes. An unmatched request fails the test and is answered
// with 599 so it is never mistaken for a provider's own 404 (register a 404
// route for not-found cases).
type Server struct {
	*httptest.Server
	t      TB
	routes []Route

	mu   sync.Mutex
	reqs []Request
}

// NewServer starts a plain-HTTP replay server closed at test cleanup.
func NewServer(t TB, routes ...Route) *Server { return newServer(t, false, routes) }

// NewTLSServer starts an HTTPS replay server (for https-only cover rules).
// Use Transport to obtain a client transport that trusts it.
func NewTLSServer(t TB, routes ...Route) *Server { return newServer(t, true, routes) }

// StatusUnmatched answers a request that matched no route.
const StatusUnmatched = 599

func newServer(t TB, useTLS bool, routes []Route) *Server {
	t.Helper()
	s := &Server{t: t}
	for _, r := range routes {
		if r.File != "" {
			b, err := os.ReadFile(r.File)
			if err != nil {
				t.Errorf("providertest: fixture %s: %v", r.File, err)
			}
			r.Body = b
		}
		if r.Method == "" {
			r.Method = http.MethodGet
		}
		if r.Status == 0 {
			r.Status = http.StatusOK
		}
		s.routes = append(s.routes, r)
	}
	h := http.HandlerFunc(s.serve)
	if useTLS {
		s.Server = httptest.NewTLSServer(h)
	} else {
		s.Server = httptest.NewServer(h)
	}
	t.Cleanup(s.Close)
	return s
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.reqs = append(s.reqs, Request{Method: r.Method, URL: *r.URL, UserAgent: r.UserAgent(), Header: r.Header.Clone()})
	s.mu.Unlock()

	q := r.URL.Query()
	for _, rt := range s.routes {
		if rt.Method != r.Method || rt.Path != r.URL.Path || !queryMatches(q, rt.Query) {
			continue
		}
		if _, ok := rt.Header["Content-Type"]; !ok {
			w.Header().Set("Content-Type", "application/json")
		}
		for k, v := range rt.Header {
			w.Header().Set(k, v)
		}
		w.WriteHeader(rt.Status)
		_, _ = w.Write(rt.Body)
		return
	}
	s.t.Errorf("providertest: unexpected request %s %s", r.Method, r.URL.RequestURI())
	w.WriteHeader(StatusUnmatched)
}

func queryMatches(q url.Values, want map[string]string) bool {
	for k, v := range want {
		if !q.Has(k) || q.Get(k) != v {
			return false
		}
	}
	return true
}

// Requests returns a copy of every request received so far.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.reqs...)
}

// Transport returns a guarded transport for this server: no proxy, loopback
// dials only, and (for a TLS server) trust in the server's certificate.
func (s *Server) Transport(t TB) *http.Transport {
	tr := Transport(t)
	if st, ok := s.Client().Transport.(*http.Transport); ok && st.TLSClientConfig != nil {
		tr.TLSClientConfig = st.TLSClientConfig.Clone()
	}
	return tr
}
