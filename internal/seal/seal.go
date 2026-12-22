// Package seal encrypts and decrypts backup files with a password, in the
// age format, so the age tool can open them without Honeycomb.
//
// Backups are written by throwaway PostgreSQL containers, which have no such
// tool. Honeycomb's own binary does it there, as `honeycomb seal` and
// `honeycomb open`, wrapped around the command that makes or reads the data
// so a failure on either side is noticed.
package seal

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"filippo.io/age"
)

// PasswordEnv is the variable the password comes in. Arguments would show up
// in the host's process list.
const PasswordEnv = "BACKUP_PASSWORD"

// ErrPassword means the password doesn't open the file.
var ErrPassword = errors.New("the backup password is wrong")

// Encrypt encrypts what's written to the returned writer into w.
func Encrypt(w io.Writer, password string) (io.WriteCloser, error) {
	r, err := age.NewScryptRecipient(password)
	if err != nil {
		return nil, err
	}
	return age.Encrypt(w, r)
}

// Decrypt returns the decrypted content of r. Reading it fails if the file
// was cut short or changed.
func Decrypt(r io.Reader, password string) (io.Reader, error) {
	id, err := age.NewScryptIdentity(password)
	if err != nil {
		return nil, err
	}
	out, err := age.Decrypt(r, id)
	var wrong *age.NoIdentityMatchError
	if errors.As(err, &wrong) {
		return nil, ErrPassword
	}
	return out, err
}

// Main runs `seal <file> <command…>`, which encrypts the command's output
// into file, or `open <file> <command…>`, which feeds the decrypted file to
// the command.
func Main(args []string) error {
	if len(args) < 3 {
		return errors.New("usage: honeycomb seal|open <file> <command> [arguments]")
	}
	password := os.Getenv(PasswordEnv)
	if password == "" {
		return errors.New(PasswordEnv + " is empty")
	}
	cmd := exec.Command(args[2], args[3:]...)
	for _, v := range os.Environ() {
		if !strings.HasPrefix(v, PasswordEnv+"=") {
			cmd.Env = append(cmd.Env, v)
		}
	}
	cmd.Stderr = os.Stderr
	if args[0] == "seal" {
		return sealTo(args[1], password, cmd)
	}
	return openFrom(args[1], password, cmd)
}

func sealTo(file, password string, cmd *exec.Cmd) error {
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	w, err := Encrypt(f, password)
	if err != nil {
		return err
	}
	cmd.Stdout = w
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w", cmd.Args[0], err)
	}
	if err := w.Close(); err != nil {
		return err
	}
	return f.Close()
}

func openFrom(file, password string, cmd *exec.Cmd) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	r, err := Decrypt(f, password)
	if err != nil {
		return err
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	cmd.Stdout = os.Stdout
	if err := cmd.Start(); err != nil {
		return err
	}
	src := &reader{r: r}
	_, copyErr := io.Copy(in, src)
	in.Close()
	runErr := cmd.Wait()
	if src.err != nil {
		return fmt.Errorf("%s is damaged: %w", file, src.err)
	}
	if runErr != nil {
		return fmt.Errorf("%s: %w", cmd.Args[0], runErr)
	}
	// tar stops reading at the archive's end marker, before the padding.
	if copyErr != nil {
		_, err := io.Copy(io.Discard, src)
		return err
	}
	return nil
}

// reader keeps the error of reading apart from the one of writing.
type reader struct {
	r   io.Reader
	err error
}

func (r *reader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if err != nil && err != io.EOF {
		r.err = err
	}
	return n, err
}
