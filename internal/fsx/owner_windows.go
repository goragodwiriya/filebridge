//go:build windows

package fsx

import "io/fs"

// Windows ACLs do not map onto owner:group; the column stays empty.
func ownerOf(fs.FileInfo) (string, string) { return "", "" }

var _ = users
var _ = groups
