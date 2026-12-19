// Package safefile reads and writes the files y2-remote keeps for itself (state files, the audit log, the settings
// file written by the settings feature) under one set of rules:
//
//   - the directory is ours, not a symbolic link, and 0700 (EnsureDir creates or tightens it)
//   - a file is opened with O_NOFOLLOW and checked on the opened descriptor (regular file, owned by us), so it cannot
//     be swapped for a link between the check and the open
//   - files are written 0600; a rewrite goes through a temporary file and rename, so a failure leaves the old file
//
// Linux and macOS share one implementation (safefile_unix.go). Windows (safefile_windows.go) applies the same rules
// with its own primitives: reparse points (symbolic links, junctions) are refused by opening with
// FILE_FLAG_OPEN_REPARSE_POINT and checking the attributes of the opened handle; the owner (GetSecurityInfo) must be
// the current user; "0700"/"0600" is a protected DACL that grants access to the current user only; new files and
// directories get that DACL when they are created; a rewrite is replaced with MoveFileEx(MOVEFILE_REPLACE_EXISTING |
// MOVEFILE_WRITE_THROUGH).
package safefile
