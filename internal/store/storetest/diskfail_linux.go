package storetest

import "C"

import "os"

const (
	failPathEnv = "STORETEST_FAIL_PATH"
	failCallEnv = "STORETEST_FAIL_CALL"
)

func failCallsOn(path, call string) (restore func()) {
	os.Setenv(failPathEnv, path)
	os.Setenv(failCallEnv, call)
	return func() {
		os.Unsetenv(failPathEnv)
		os.Unsetenv(failCallEnv)
	}
}

func FailSyncOf(path string) (restore func()) {
	return failCallsOn(path, "fsync")
}

func FailWritesTo(path string) (restore func()) {
	return failCallsOn(path, "pwrite64")
}
