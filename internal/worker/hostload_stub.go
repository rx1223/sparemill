//go:build (!darwin && !linux) || (darwin && !cgo)

package worker

import "errors"

func smartSupported() bool { return false }

func readHostCounters(string) (hostCounters, error) {
	return hostCounters{}, errors.New("host load sampling unavailable")
}
