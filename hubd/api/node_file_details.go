package api

import (
	"net/http"
	"strconv"
)

// nodeFileDetails binds the operator's preview policy to the node's fresh parser.
// Caller cap values are overwritten, including repeated query parameters.
func (a *API) nodeFileDetails(w http.ResponseWriter, r *http.Request) {
	capBytes, err := a.Store.PreviewCap(r.Context())
	if err != nil {
		a.fail(w, r, "could not read preview cap", err)
		return
	}
	forwarded := r.Clone(r.Context())
	query := forwarded.URL.Query()
	query.Set("cap", strconv.FormatInt(capBytes, 10))
	forwarded.URL.RawQuery = query.Encode()
	forwarded.SetPathValue("path", "files/details")
	a.proxy(w, forwarded)
}
