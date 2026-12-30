package bcrypt

import "sync"

var unknownUserHash = sync.OnceValue(func() string {
	hash, _ := HashPassword("no user has this password", DefaultCost)
	return hash
})

// VerifyForUnknownUser takes as long as VerifyPassword. Call it when the user
// does not exist, so that the time of the answer does not tell who exists.
func VerifyForUnknownUser(plaintext string) {
	_ = VerifyPassword(unknownUserHash(), plaintext)
}
