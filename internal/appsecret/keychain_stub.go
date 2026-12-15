//go:build !darwin || !cgo

package appsecret

func platformKeychain() keychain { return nil }
