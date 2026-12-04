// Package strays finds the processes a run of Colony left behind once they left its process
// group: daemons a tool starts for itself (ibtoold of Xcode, the daemon of Gradle) detach and
// outlive the run. Each run marks its processes with a variable of its own (COLONY_RUN), which
// they inherit.
package strays

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// Variable is the name of the variable marking the processes of a run.
const Variable = "COLONY_RUN"

// Scope is what the marks of the runs of a root start with: what a service of Colony started
// before (it exited, it was updated) is found again by the next one.
func Scope(root string) string {
	sum := sha256.Sum256([]byte(root))
	return Variable + "=" + hex.EncodeToString(sum[:6]) + "."
}

// Marker is a new mark of a run of the root of scope, as the NAME=value line its processes
// inherit.
func Marker(scope string) string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return scope + hex.EncodeToString(b)
}

// Kill kills every process of the user carrying marker in its environment, but self.
func Kill(marker string) int {
	return kill(marker, false, true)
}

// KillScope kills every process of the user a run of the root of scope left: at the start of
// its service, none of them is its own.
func KillScope(scope string) int {
	return kill(scope, true, true)
}

// CountScope counts the processes of the user a run of the root of scope started that still run.
func CountScope(scope string) int {
	return kill(scope, true, false)
}

func kill(marker string, prefix, really bool) int {
	if marker == "" {
		return 0
	}
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.uid", os.Getuid())
	if err != nil {
		return 0
	}
	killed := 0
	for _, p := range procs {
		pid := int(p.Proc.P_pid)
		if pid <= 1 || pid == os.Getpid() {
			continue
		}
		if carries(pid, marker, prefix) {
			if !really || syscall.Kill(pid, syscall.SIGKILL) == nil {
				killed++
			}
		}
	}
	return killed
}

// carries reads the arguments and environment of a process (kern.procargs2: argc, the path of
// its program, its arguments, then its environment) and says whether marker is a line of it, or
// begins one. macOS hides the environment of its own programs, never of those of the user.
func carries(pid int, marker string, prefix bool) bool {
	raw, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil || len(raw) < 4 {
		return false
	}
	return inEnvironment(raw, []byte(marker), prefix)
}

// inEnvironment says whether marker is a line of the environment of kern.procargs2, or begins one:
// the path of the program, then the zeros padding it, then argc arguments, then the environment.
func inEnvironment(raw, marker []byte, prefix bool) bool {
	argc := int(binary.LittleEndian.Uint32(raw[:4]))
	fields := bytes.Split(raw[4:], []byte{0})
	i := 1
	for i < len(fields) && len(fields[i]) == 0 {
		i++
	}
	i += argc
	for ; i < len(fields); i++ {
		if bytes.Equal(fields[i], marker) || (prefix && bytes.HasPrefix(fields[i], marker)) {
			return true
		}
	}
	return false
}
