package appsecret

import "sync"

// UseTestStore installs an isolated in-memory keychain for a non-parallel
// integration test. There is no runtime configuration for this backend.
func UseTestStore(t interface{ Cleanup(func()) }) {
	vaultMu.Lock()
	previous := vault
	vault = &memoryKeychain{}
	vaultMu.Unlock()
	t.Cleanup(func() {
		vaultMu.Lock()
		vault = previous
		vaultMu.Unlock()
	})
}

type memoryKeychain struct{ items sync.Map }

func (kc *memoryKeychain) add(account, value string) bool {
	_, exists := kc.items.LoadOrStore(account, value)
	return !exists
}

func (kc *memoryKeychain) read(account string) (string, bool) {
	item, _ := kc.items.Load(account)
	value, ok := item.(string)
	return value, ok
}

func (kc *memoryKeychain) remove(account string) bool {
	kc.items.Delete(account)
	return true
}
