package fsx

import (
	"testing"
	"time"
)

func TestPaths(t *testing.T) {
	cases := map[string]string{
		"": "/", ".": "/", "a/b": "/a/b", "/a//b/./c/..": "/a/b", "/../..": "/", `\x\y`: "/x/y",
	}
	for in, want := range cases {
		if got := Normalise(in); got != want {
			t.Errorf("Normalise(%q) = %q, want %q", in, got, want)
		}
	}
	if Parent("/a/b") != "/a" || Parent("/a") != "/" || Parent("/") != "/" {
		t.Error("Parent")
	}
	if !Contains("/a", "/a/b") || Contains("/a", "/ab") || !Contains("/", "/x") {
		t.Error("Contains")
	}
	if WithSuffix("index.php", " (1)") != "index (1).php" || WithSuffix("README", " (1)") != "README (1)" {
		t.Error("WithSuffix")
	}
	if Ext(".htaccess") != "htaccess" || Ext("a.TAR") != "tar" || Ext("noext") != "" {
		t.Error("Ext")
	}
	if SafeName("../x") != "..x" || SafeName("..") != "" {
		t.Error("SafeName")
	}
}

func TestParseMLSD(t *testing.T) {
	lines := []string{
		"type=cdir;modify=20240101000000; .",
		"type=dir;modify=20240102030405;UNIX.mode=0755;UNIX.owner=web;UNIX.group=www; public_html",
		"type=file;size=1234;modify=20240102030405;UNIX.mode=0644;UNIX.uid=1000;UNIX.gid=1000; a file.txt",
	}
	entries := parseMLSD(lines, "/home")
	if len(entries) != 2 {
		t.Fatalf("got %d entries", len(entries))
	}
	dir, file := entries[0], entries[1]
	if dir.Type != "dir" || *dir.Perms != 0o755 || dir.Owner != "web" || dir.Path != "/home/public_html" {
		t.Errorf("dir %+v", dir)
	}
	if file.Size != 1234 || file.Name != "a file.txt" || file.Owner != "1000" || file.Mtime != time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC).Unix() {
		t.Errorf("file %+v", file)
	}
}

func TestParseList(t *testing.T) {
	lines := []string{
		"total 12",
		"drwxr-xr-x    2 owner    group        4096 Jan 12  2023 folder",
		"-rw-r--r--    1 owner    group         512 Mar  3 09:31 notes.txt",
		"lrwxrwxrwx    1 owner    group          11 Mar  3 09:31 link -> target/dir",
		"01-12-24  09:31AM       <DIR>          Windows Dir",
		"01-12-24  09:31AM                  42 win.txt",
	}
	entries := parseList(lines, "/")
	if len(entries) != 5 {
		t.Fatalf("got %d entries: %+v", len(entries), entries)
	}
	if entries[0].Type != "dir" || *entries[0].Perms != 0o755 {
		t.Errorf("unix dir %+v", entries[0])
	}
	if entries[1].Size != 512 || *entries[1].Perms != 0o644 || entries[1].Mtime == 0 {
		t.Errorf("unix file %+v", entries[1])
	}
	if entries[2].Type != "link" || entries[2].Target != "target/dir" || !entries[2].TargetIsDir {
		t.Errorf("link %+v", entries[2])
	}
	if entries[3].Type != "dir" || entries[3].Name != "Windows Dir" || entries[4].Size != 42 {
		t.Errorf("dos %+v %+v", entries[3], entries[4])
	}
}
