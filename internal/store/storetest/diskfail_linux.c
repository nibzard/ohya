#define _GNU_SOURCE
#include <dlfcn.h>
#include <errno.h>
#include <limits.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

static int fail_target(int fd, const char *call) {
	const char *path = getenv("STORETEST_FAIL_PATH");
	const char *want = getenv("STORETEST_FAIL_CALL");
	if (path == 0 || want == 0 || strcmp(want, call) != 0) return 0;
	char link[32], target[PATH_MAX + 1];
	snprintf(link, sizeof link, "/proc/self/fd/%d", fd);
	ssize_t n = readlink(link, target, PATH_MAX);
	if (n <= 0) return 0;
	target[n] = 0;
	return strcmp(target, path) == 0;
}

int fsync(int fd) {
	static int (*next)(int);
	if (!next) next = (int (*)(int))dlsym(RTLD_NEXT, "fsync");
	if (fail_target(fd, "fsync")) {
		errno = ENOSPC;
		return -1;
	}
	return next(fd);
}

ssize_t pwrite64(int fd, const void *buf, size_t n, off64_t off) {
	static ssize_t (*next)(int, const void *, size_t, off64_t);
	if (!next) next = (ssize_t (*)(int, const void *, size_t, off64_t))dlsym(RTLD_NEXT, "pwrite64");
	if (fail_target(fd, "pwrite64")) {
		errno = ENOSPC;
		return -1;
	}
	return next(fd, buf, n, off);
}
