package docker

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/urmzd/humagen-sdk/sandbox/isolate"
)

// envFileFD is where docker exec reads a command's variables: the first of
// cmd.ExtraFiles, a pipe this process writes them to.
const envFileFD = "/dev/fd/3"

// maxEnvLine is the longest line the docker CLI reads from an env file: it
// scans lines with bufio's default limit.
const maxEnvLine = bufio.MaxScanTokenSize - 1

// commandEnv splits a command's variables between the env file and the
// docker CLI's own environment.
//
// The CLI must not run with a command's variables as its own: they are the
// workload's, and the CLI reads some of them for itself. The egress gate's
// HTTP_PROXY and HTTPS_PROXY, given to every command of a lease with a way
// out, would send the CLI's own requests to a remote daemon through the
// gate, which refuses them; the CLI then exits 1 before the command starts,
// and the failure reads as the command's. So each variable goes in the env
// file, which the CLI hands to the daemon without reading it as its own.
//
// A variable the file cannot carry (a value over more than one line, bytes
// that are not UTF-8, a line too long, a name the file reads otherwise) is
// passed as before, through the CLI's environment and --env by name, unless
// the CLI reads that name: then the command is refused.
//
// file is nil when every variable goes the other way; env is sorted.
func commandEnv(vars map[string]string) (file []byte, env []string, err error) {
	var b bytes.Buffer
	for _, k := range sortedKeys(vars) {
		v := vars[k]
		if fileSafe(k, v) {
			b.WriteString(k + "=" + v + "\n")
			continue
		}
		if cliReads(k) {
			return nil, nil, fmt.Errorf("%w: docker: env %q: the docker CLI reads it, and its value cannot be passed apart from the CLI's own", isolate.ErrInvalidCommand, k)
		}
		env = append(env, k+"="+v)
	}
	if b.Len() > 0 {
		file = b.Bytes()
	}
	return file, env, nil
}

// fileSafe reports whether the docker CLI reads the line k=v from an env
// file as exactly that variable.
func fileSafe(k, v string) bool {
	if !utf8.ValidString(k) || !utf8.ValidString(v) || len(k)+1+len(v) > maxEnvLine {
		return false
	}
	if strings.HasPrefix(k, "#") || strings.IndexFunc(k, unicode.IsSpace) >= 0 {
		return false
	}
	return !strings.ContainsAny(v, "\n\r")
}

// cliReads reports whether the docker CLI, or the Go runtime it is built
// on, reads the variable k for itself. DOCKER_ variables are refused before
// this (Exec).
func cliReads(k string) bool {
	u := strings.ToUpper(k)
	switch u {
	case "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY", "REQUEST_METHOD",
		"HOME", "PATH", "TMPDIR", "USER", "SSH_AUTH_SOCK",
		"SSL_CERT_FILE", "SSL_CERT_DIR", "GODEBUG":
		return true
	}
	return strings.HasPrefix(u, "XDG_") || strings.HasPrefix(u, "DOCKER_") || strings.HasPrefix(u, "LD_")
}

// runWithEnvFile runs cmd with file readable at envFileFD, written to a
// pipe so the values touch neither the disk nor the CLI's arguments.
func runWithEnvFile(cmd *exec.Cmd, file []byte) error {
	if file == nil {
		return cmd.Run()
	}
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	cmd.ExtraFiles = []*os.File{r}
	err = cmd.Start()
	// The child holds its own copy; with ours closed, a CLI that ends
	// without reading ends the write below.
	_ = r.Close()
	if err != nil {
		_ = w.Close()
		return err
	}
	go func() {
		_, _ = w.Write(file)
		_ = w.Close()
	}()
	return cmd.Wait()
}
