package daos

import "errors"

var (
	ErrNotFound                = errors.New("not found")
	ErrWalletAlreadyRegistered = errors.New("wallet address is already registered")
)
