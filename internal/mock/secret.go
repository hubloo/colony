package mock

import (
	"crypto/sha256"
	"errors"

	"github.com/hubloo/colony/internal/rootsecret"
)

// SecretFile is the name of the secret the keys of the mocks are made with, in the folder of the
// state of Colony.
const SecretFile = "mocks.secret"

// secretSize is the size of a secret, that of the hash it keys.
const secretSize = sha256.Size

// ErrInvalidSecret is returned for a secret file that is not one.
var ErrInvalidSecret = errors.New("INVALID_MOCK_SECRET")

// LoadSecret reads the secret of the keys of the mocks kept in dir, the folder of the state of
// Colony, and makes it the first time: random, readable by its owner alone, and kept, so that the
// URLs of the mocks stay those the commands were given across the starts of the service. Two
// services making it at once keep the one written first.
func LoadSecret(dir string) ([]byte, error) {
	return rootsecret.Load(dir, SecretFile, secretSize, ErrInvalidSecret) //nolint:wrapcheck // names the secret
}
