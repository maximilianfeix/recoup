package cli

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/maximilianfeix/recoup/internal/core"
)

// backupSuffix marks the previous content of a file that was overwritten.
const backupSuffix = ".before-recoup"

type write struct {
	target  string
	entry   *core.Entry
	replace bool // target exists and may be replaced
}

// run puts the content in place. It creates the file under a temporary name
// first, so a crash never leaves half a file, and it never replaces anything
// unless the plan says so. Everything goes through root, which refuses links
// that lead out of the folder. It returns the path of the backup, if any.
func (w write) run(root *os.Root) (backup string, err error) {
	if core.Forbidden(w.target) {
		return "", fmt.Errorf("%s is in a place recoup does not write to", w.target)
	}
	name, err := filepath.Rel(root.Name(), w.target)
	if err != nil {
		return "", err
	}
	if !filepath.IsLocal(name) {
		return "", fmt.Errorf("%s is outside %s", w.target, root.Name())
	}
	dir := filepath.Dir(name)
	if err := root.MkdirAll(dir, 0o777); err != nil {
		return "", err
	}
	mode := fs.FileMode(0o666) // less what the umask takes away
	if w.entry.Exec {
		mode = 0o777
	}
	if private(name) {
		mode = 0o600
	}
	st, err := root.Lstat(name)
	exists := err == nil
	switch {
	case exists && !w.replace:
		return "", fmt.Errorf("%s exists", w.target)
	case exists && !st.Mode().IsRegular():
		return "", fmt.Errorf("%s is not a regular file", w.target)
	case exists && st.Mode().Perm()&0o200 == 0:
		return "", fmt.Errorf("%s is read-only", w.target)
	case !exists && !errors.Is(err, fs.ErrNotExist):
		return "", err
	}

	var b [6]byte
	_, _ = rand.Read(b[:])
	tmp := filepath.Join(dir, ".recoup-"+hex.EncodeToString(b[:]))
	defer func() { _ = root.Remove(tmp) }()
	if err := create(root, tmp, w.entry.Content, mode); err != nil {
		return "", err
	}
	if !exists {
		// Link fails if the target appeared in the meantime. Not every file
		// system can link, so fall back to an exclusive create.
		if root.Link(tmp, name) == nil {
			return "", nil
		}
		return "", create(root, name, w.entry.Content, mode)
	}
	if err := root.Chmod(tmp, st.Mode().Perm()); err != nil {
		return "", err
	}
	kept, err := keep(root, name, st.Mode().Perm())
	if err != nil {
		return "", err
	}
	if err := root.Rename(tmp, name); err != nil {
		_ = root.Remove(kept)
		return "", err
	}
	return filepath.Join(root.Name(), kept), nil
}

func create(root *os.Root, name string, content []byte, mode fs.FileMode) error {
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = f.Write(content)
	return errors.Join(err, f.Sync(), f.Close())
}

// keep gives the current file a second name that is still free. The link holds
// on to the old content when the first name is taken over.
func keep(root *os.Root, name string, mode fs.FileMode) (string, error) {
	backup := name + backupSuffix
	for i := 2; i < 1000; i++ {
		err := root.Link(name, backup)
		if err != nil && !errors.Is(err, fs.ErrExist) {
			var old []byte
			if old, err = root.ReadFile(name); err == nil {
				err = create(root, backup, old, mode)
			}
		}
		if err == nil {
			return backup, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", err
		}
		backup = fmt.Sprintf("%s%s-%d", name, backupSuffix, i)
	}
	return "", fmt.Errorf("too many backups of %s", name)
}

// linked returns the first link on the way from the project to p, or "". A
// project can bring its own links, and --to must not follow one unnoticed.
func linked(project, p string) string {
	rel, err := filepath.Rel(project, p)
	if err != nil || rel == "." || !filepath.IsLocal(rel) {
		return ""
	}
	at := project
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		at = filepath.Join(at, part)
		// Windows junctions are reported as irregular, not as symlinks.
		if st, err := os.Lstat(at); err == nil && st.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
			return at
		}
	}
	return ""
}

// private reports files that usually hold secrets.
func private(p string) bool {
	b := strings.ToLower(filepath.Base(p))
	for _, s := range []string{".env", "id_", ".npmrc", ".netrc", "_netrc", ".pypirc", ".pgpass", "credentials", "secret"} {
		if strings.HasPrefix(b, s) {
			return true
		}
	}
	for _, s := range []string{".pem", ".key", ".p12", ".pfx", ".kdbx", ".tfstate", ".tfvars"} {
		if strings.HasSuffix(b, s) {
			return true
		}
	}
	return false
}
