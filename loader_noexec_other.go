// loader_noexec_other.go is the non-Linux stub for checkNoexec.

//go:build (amd64 || arm64) && (darwin || freebsd || netbsd)

package ffi

func checkNoexec(path string, err error) error {
	return err
}
