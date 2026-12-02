//go:build !unix

package tools

func acquireFileLock(lockPath string) (func(), error) {
	return func() {}, nil
}
