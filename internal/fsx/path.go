package fsx

import (
	"path"
	"strings"
)

// Normalise collapses ".", ".." and duplicate slashes. The result always
// starts with "/" - every driver speaks POSIX paths, the local driver maps
// them to the host's own form (see local_paths.go).
func Normalise(p string) string {
	p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	if p == "" || p == "." {
		return "/"
	}
	out := make([]string, 0, 8)
	for _, segment := range strings.Split(p, "/") {
		switch segment {
		case "", ".":
		case "..":
			if len(out) > 0 {
				out = out[:len(out)-1]
			}
		default:
			out = append(out, segment)
		}
	}
	return "/" + strings.Join(out, "/")
}

// Join appends parts to base and normalises the result.
func Join(base string, parts ...string) string {
	p := base
	for _, part := range parts {
		p = strings.TrimRight(p, "/") + "/" + strings.TrimLeft(part, "/")
	}
	return Normalise(p)
}

// Parent of p; the parent of "/" is "/".
func Parent(p string) string {
	p = Normalise(p)
	if p == "/" {
		return "/"
	}
	i := strings.LastIndex(p, "/")
	if i <= 0 {
		return "/"
	}
	return p[:i]
}

// Name is the last segment of p.
func Name(p string) string {
	p = Normalise(p)
	if p == "/" {
		return "/"
	}
	return p[strings.LastIndex(p, "/")+1:]
}

// Contains reports whether child sits inside parent (or is parent).
func Contains(parent, child string) bool {
	parent = strings.TrimRight(Normalise(parent), "/")
	child = strings.TrimRight(Normalise(child), "/")
	if parent == "" {
		return true
	}
	return child == parent || strings.HasPrefix(child, parent+"/")
}

// SafeName strips anything that could break out of a directory.
func SafeName(name string) string {
	name = strings.TrimSpace(name)
	name = strings.NewReplacer("/", "", "\\", "", "\x00", "").Replace(name)
	if name == "." || name == ".." {
		return ""
	}
	return name
}

// WithSuffix turns "index.php" + " (1)" into "index (1).php".
func WithSuffix(name, suffix string) string {
	ext := path.Ext(name)
	if ext == "" || ext == name {
		return name + suffix
	}
	return strings.TrimSuffix(name, ext) + suffix + ext
}

// Ext is the lower-case extension without the dot ("" for none).
func Ext(name string) string {
	ext := path.Ext(name)
	if ext == "" || ext == name {
		// ".htaccess" has no stem; its extension is "htaccess".
		if strings.HasPrefix(name, ".") && strings.Count(name, ".") == 1 {
			return strings.ToLower(name[1:])
		}
		return ""
	}
	return strings.ToLower(ext[1:])
}
