package notification

import (
	"github.com/a-digi/coco-iam/src/auth/crypto/secretbox"
	"github.com/a-digi/coco-logger/logger"
	"github.com/a-digi/coco-notification/mailer"
)

// WithPlainPassword decrypts the password of a global SMTP account. The
// accounts store of coco-notification keeps what it is given, so the admin
// handlers encrypt before they save.
func WithPlainPassword(cfg mailer.Config, log logger.Logger) mailer.Config {
	plain, err := secretbox.DecryptMarked(cfg.Password)
	if err != nil && log != nil {
		log.Error("notification: decrypt SMTP password failed: %v", err)
	}
	cfg.Password = plain
	return cfg
}
