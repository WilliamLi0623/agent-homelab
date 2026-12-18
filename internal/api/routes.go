package api

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/controllerauth"
)

type principalContextKey struct{}

func principalFromContext(ctx context.Context) *controllerauth.Principal {
	if ctx == nil {
		return nil
	}
	p, _ := ctx.Value(principalContextKey{}).(*controllerauth.Principal)
	return p
}

type authClass string

const (
	authPublic          authClass = "public"
	authPrincipal       authClass = "principal"
	authRoutingState    authClass = "routing-state"
	authSessionOperator authClass = "session-operator"
	authTaskRecovery    authClass = "task-recovery"
)

// Route describes a registered pattern, not a client-controlled URL.
type Route struct {
	Pattern string
	Class   authClass
	Scope   string
}

// routeMux deliberately exposes no unclassified registration method.
type routeMux struct {
	handler *http.ServeMux
	routes  []Route
}

func newRouteMux() *routeMux                                         { return &routeMux{handler: http.NewServeMux()} }
func (m *routeMux) ServeHTTP(w http.ResponseWriter, r *http.Request) { m.handler.ServeHTTP(w, r) }

// Routes returns an independent snapshot for coverage checks.
func (s *Server) Routes() []Route { return append([]Route(nil), s.mux.routes...) }

func (s *Server) route(pattern string, class authClass, scope string, next http.HandlerFunc) {
	switch class {
	case authPrincipal:
		if !controllerauth.KnownScope(scope) {
			panic("principal route requires a known scope")
		}
	case authPublic, authRoutingState, authSessionOperator, authTaskRecovery:
		if scope != "" {
			panic("non-principal route cannot carry scopes")
		}
	default:
		panic("route requires an explicit authentication class")
	}
	s.mux.handler.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		if class == authPrincipal && s.requestAuth != nil {
			p := s.requestAuth.Authenticate(r)
			outcome := "allowed"
			code := 0
			if p == nil {
				outcome = "unauthorized"
				code = http.StatusUnauthorized
			} else if !p.Allows(scope) {
				outcome = "forbidden"
				code = http.StatusForbidden
			}
			s.authAudit.record(p.Name(), pattern, outcome, r)
			if code != 0 {
				w.Header().Set("Cache-Control", "no-store")
				if code == http.StatusUnauthorized {
					w.Header().Set("WWW-Authenticate", "Bearer")
				}
				writeJSON(w, code, map[string]string{"error": outcome})
				return
			}
			if s.rateLimiter != nil {
				release, allowed := s.rateLimiter.allow(p.Name(), rateClassFor(scope))
				if !allowed {
					writeRateLimited(w)
					return
				}
				defer release()
			}
			r = r.WithContext(context.WithValue(r.Context(), principalContextKey{}, p))
		}
		next(w, r)
	})
	s.mux.routes = append(s.mux.routes, Route{Pattern: pattern, Class: class, Scope: scope})
}

// EnableRequestAuth enables enforcement before the server is served. A second
// call is refused; credentials and mode cannot be changed on a running server.
// Constructors remain configurable for in-memory tests; the executable always
// loads a non-empty authenticator before opening its database and installs it
// before serving requests.
func (s *Server) EnableRequestAuth(auth *controllerauth.Authenticator, logger *log.Logger) error {
	if s.requestAuth != nil {
		return errors.New("Controller request authentication is already enabled")
	}
	if !auth.Valid() {
		return errors.New("Controller request authentication requires principals")
	}
	for _, token := range []string{s.routingStateToken, s.sessionOperatorToken, s.taskOperatorToken} {
		if auth.UsesToken(token) {
			return errors.New("Controller principal must not reuse a special-route token")
		}
	}
	s.requestAuth = auth
	s.authAudit = &requestAuthAudit{logger: logger}
	return nil
}

type requestAuthAudit struct {
	mu                 sync.Mutex
	logger             *log.Logger
	window             time.Time
	denied, suppressed int
}

func (a *requestAuthAudit) record(principal, pattern, outcome string, r *http.Request) {
	if a == nil || a.logger == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	if a.window.IsZero() || now.Sub(a.window) >= time.Second {
		if a.suppressed > 0 {
			a.logger.Printf("controller auth mode=enforce suppressed=%d", a.suppressed)
		}
		a.window = now
		a.denied = 0
		a.suppressed = 0
	}
	if outcome != "allowed" {
		if a.denied >= 20 {
			a.suppressed++
			return
		}
		a.denied++
	}
	// Request URLs, arguments, headers, credentials and hashes are never logged.
	if outcome == "allowed" {
		a.logger.Printf("controller auth principal=%s route=%q outcome=%s mode=enforce", principal, pattern, outcome)
		return
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = ""
	}
	a.logger.Printf("controller auth principal=%s route=%q outcome=%s mode=enforce remote=%q", principal, pattern, outcome, host)
}

// IntakePausedReason is the fixed, machine-readable refusal a paused
// Controller returns from every work-creating route.
const IntakePausedReason = "intake_paused"

// PauseIntake makes every work-creating route refuse with HTTP 503 and
// IntakePausedReason before it reads the request body or writes any state.
// Observation, cancellation, completion, release, recovery and settlement
// routes are not intake routes and keep working. The executable calls this
// from deployment configuration before serving; it is never cleared at run
// time.
func (s *Server) PauseIntake() { s.intakePaused.Store(true) }

// IntakePaused reports whether work-creating routes are refused.
func (s *Server) IntakePaused() bool { return s.intakePaused.Load() }

// IntakeRoutes returns an independent snapshot of the patterns gated by
// PauseIntake, for coverage checks.
func (s *Server) IntakeRoutes() []string { return append([]string(nil), s.intakeRoutes...) }

func (s *Server) intakeState() string {
	if s.IntakePaused() {
		return "paused"
	}
	return "open"
}

// intakeRoute registers a route that creates or starts work. The pause check
// always runs after the route's own authentication (principal or Session
// operator), so an unauthenticated caller still receives 401, and before
// the handler decodes the body, consumes an idempotency key or touches the
// store or infrastructure.
func (s *Server) intakeRoute(pattern string, class authClass, scope string, next http.HandlerFunc) {
	gated := s.intakeGate(next)
	switch class {
	case authPrincipal:
		// route() authenticates the principal before calling gated.
	case authSessionOperator:
		gated = s.operatorOnly(gated)
	default:
		panic("intake route requires principal or Session operator authentication")
	}
	s.route(pattern, class, scope, gated)
	s.intakeRoutes = append(s.intakeRoutes, pattern)
}

func (s *Server) intakeGate(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.IntakePaused() {
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": IntakePausedReason})
			return
		}
		next(w, r)
	}
}
