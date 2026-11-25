package api

import "net/http"

// OperatorRoute is one operator endpoint, including its HTTP method when restricted.
// Handler retains route-specific wrappers such as cache controls.
type OperatorRoute struct {
	Pattern string
	Handler http.HandlerFunc
}

// operatorRoutes collects the route table before an HTTP mux is constructed.
// Both direct and loop-registered endpoints append to the same inventory.
type operatorRoutes []OperatorRoute

func (routes *operatorRoutes) HandleFunc(pattern string, handler http.HandlerFunc) {
	*routes = append(*routes, OperatorRoute{Pattern: pattern, Handler: handler})
}

// noStore marks an answer as one no cache may keep: every answer it wraps is
// private to the operator.
func noStore(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { w.Header().Set("Cache-Control", "no-store"); next(w, r) }
}
