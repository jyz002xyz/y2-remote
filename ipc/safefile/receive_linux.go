package safefile

import "golang.org/x/sys/unix"

// renameNoReplace renames from to to within the directory dirfd, failing with EEXIST if to exists.
func renameNoReplace(dirfd int, from, to string) error {
	return unix.Renameat2(dirfd, from, dirfd, to, unix.RENAME_NOREPLACE)
}

func freeBytes(st *unix.Statfs_t) uint64 {
	return st.Bavail * uint64(st.Bsize)
}
