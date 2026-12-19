// Package winacl holds the Windows security-descriptor helpers shared by ipc/safefile and ipc/conffile: the current
// user, the owner and DACL of an open file, and the "private" DACL (the current user only) that stands in for the
// 0700/0600 modes of the Unix implementation. On other operating systems the package is empty.
package winacl
