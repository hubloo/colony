package loginshell

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// recordTimeout bounds the read of the user record.
const recordTimeout = 2 * time.Second

// ReadUser reads the login shell and the home directory of the account of the process from its
// record, as getpwuid reads it, never from SHELL nor HOME, which launchd sets on its own. Without
// cgo, the record is read through Open Directory by id -P. A field it cannot read is empty.
func ReadUser(ctx context.Context) User {
	ctx, cancel := context.WithTimeout(ctx, recordTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/bin/id", "-P").Output()
	if err != nil {
		return User{}
	}
	return userOfRecord(string(out))
}

// userOfRecord reads an entry of the password database of macOS (name, password, uid, gid,
// class, change, expire, gecos, home, shell): its last two fields, each when it is an absolute
// path.
func userOfRecord(entry string) User {
	line, _, _ := strings.Cut(strings.TrimSpace(entry), "\n")
	fields := strings.Split(line, ":")
	if len(fields) < 7 {
		return User{}
	}
	absolute := func(field string) string {
		field = strings.TrimSpace(field)
		if !filepath.IsAbs(field) {
			return ""
		}
		return filepath.Clean(field)
	}
	return User{Shell: absolute(fields[len(fields)-1]), Home: absolute(fields[len(fields)-2])}
}
