//go:build !(darwin && !ios) && !(windows && (amd64 || arm64 || loong64))

package mygo

import "github.com/egoist/mygo/internal/platform"

func supportsSessionProxy() bool { return false }
func openProxyStore(platform.AppController, platform.DataStoreOptions) (platform.DataStore, error) {
	return nil, platform.ErrUnsupported
}
