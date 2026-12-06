//go:build !windows

package fsx

import (
	"io/fs"
	"os/user"
	"strconv"
	"syscall"
)

func ownerOf(info fs.FileInfo) (string, string) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", ""
	}
	return userName(st.Uid), groupName(st.Gid)
}

func userName(uid uint32) string {
	nameMu.Lock()
	defer nameMu.Unlock()
	if name, ok := users[uid]; ok {
		return name
	}
	name := strconv.FormatUint(uint64(uid), 10)
	if u, err := user.LookupId(name); err == nil {
		name = u.Username
	}
	users[uid] = name
	return name
}

func groupName(gid uint32) string {
	nameMu.Lock()
	defer nameMu.Unlock()
	if name, ok := groups[gid]; ok {
		return name
	}
	name := strconv.FormatUint(uint64(gid), 10)
	if g, err := user.LookupGroupId(name); err == nil {
		name = g.Name
	}
	groups[gid] = name
	return name
}
