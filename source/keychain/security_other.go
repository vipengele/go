//go:build !darwin

package keychain

func platformRun() runFunc { return nil }
