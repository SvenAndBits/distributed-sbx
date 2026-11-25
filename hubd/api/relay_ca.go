package api

import (
	"net/http"
)

// relayCertificate serves only the public browser CA, without login. A hub
// whose TLS listener has never initialized its CA reports unavailable rather
// than returning the guest CA or inventing an empty certificate download.
func (a *API) relayCertificate(w http.ResponseWriter, r *http.Request) {
	certificate, err := a.Store.RelayCertificate(r.Context())
	if err != nil {
		a.fail(w, r, "could not read the relay certificate", err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if len(certificate) == 0 {
		http.Error(w, "relay CA is not initialized; configure relay-listen", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/x-pem-file")
	w.Header().Set("Content-Disposition", `attachment; filename="distributed-relay-ca.pem"`)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if _, err := w.Write(certificate); err != nil {
		a.log().Warn("relay certificate download ended", "error", err)
	}
}
