package oauthgrant

import (
	"fmt"
	"log/slog"
)

// Grants, broker messages and minted secrets carry real OAuth tokens. Their
// fmt verbs (%v, %+v, %#v, %s) and slog values print whether a secret is set,
// never its value, so a test failure or log line cannot leak one.

const redacted = "[redacted]"

// redact keeps the distinction between an absent and a present secret.
func redact(secret string) string {
	if secret == "" {
		return ""
	}
	return redacted
}

func (g Grant) String() string {
	return fmt.Sprintf("{Access:%s Refresh:%s Generation:%d}", redact(g.Access), redact(g.Refresh), g.Generation)
}

func (g Grant) GoString() string { return "oauthgrant.Grant" + g.String() }

func (g Grant) LogValue() slog.Value { return slog.StringValue(g.String()) }

func (r Request) String() string {
	type plain Request // drops these methods, so formatting does not recurse
	r.Access, r.Refresh, r.Value = redact(r.Access), redact(r.Refresh), redact(r.Value)
	return fmt.Sprintf("%+v", plain(r))
}

func (r Request) GoString() string { return "oauthgrant.Request" + r.String() }

func (r Request) LogValue() slog.Value { return slog.StringValue(r.String()) }

func (r Response) String() string {
	type plain Response // drops these methods, so formatting does not recurse
	r.Access, r.Refresh = redact(r.Access), redact(r.Refresh)
	// Minted elements format through MintedSecret.String.
	return fmt.Sprintf("%+v", plain(r))
}

func (r Response) GoString() string { return "oauthgrant.Response" + r.String() }

func (r Response) LogValue() slog.Value { return slog.StringValue(r.String()) }

func (m MintedSecret) String() string {
	return fmt.Sprintf("{Sentinel:%s Value:%s}", m.Sentinel, redact(m.Value))
}

func (m MintedSecret) GoString() string { return "oauthgrant.MintedSecret" + m.String() }

func (m MintedSecret) LogValue() slog.Value { return slog.StringValue(m.String()) }
