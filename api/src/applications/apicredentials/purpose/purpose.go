// Package purpose enumerates the permissions a machine-auth API
// credential can carry. New purposes are added by declaring a new
// constant here; no schema change is needed — the `purposes` JSON
// column holds an opaque list of these strings.
package purpose

// Purpose is the typed form of the strings stored in the credential's
// `purposes` JSON array. Using a named type catches typos at the
// handler boundary (handlers can't pass arbitrary strings to the
// authn function).
type Purpose string

const (
	// SecurityKeyRead lets a credential GET the application's public RSA
	// signing keys under `/a/{org}/{ws}/{app}/security-key`.
	SecurityKeyRead Purpose = "security_key:read"
	// PrivateSecurityKeyRead lets a credential GET the active private key
	// under `/a/{org}/{ws}/{app}/security-key/private`. Whoever has this
	// key can create tokens for every user of the application.
	PrivateSecurityKeyRead Purpose = "security_key:private:read"
)

// String returns the raw purpose string for storage / comparison.
func (p Purpose) String() string { return string(p) }
