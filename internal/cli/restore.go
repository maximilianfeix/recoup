package cli

import (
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

// write puts the content in place. It creates the file under a temporary name
// first, so a crash never leaves half a file, and it never replaces anything
// unless the plan says so. It returns the path of the backup, if it made one.
func (w write) run(root string) (backup string, err error) {
	dir := filepath.Dir(w.target)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	if err := inside(root, dir); err != nil {
		return "", err
	}
	mode := fs.FileMode(0o644)
	st, err := os.Lstat(w.target)
	switch {
	case err == nil && !w.replace:
		return "", fmt.Errorf("%s exists", w.target)
	case err == nil && !st.Mode().IsRegular():
		return "", fmt.Errorf("%s is not a regular file", w.target)
	case err == nil:
		mode = st.Mode().Perm()
	case !errors.Is(err, fs.ErrNotExist):
		return "", err
	case private(w.target):
		mode = 0o600
	}
	tmp, err := os.CreateTemp(dir, ".recoup-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(w.entry.Content)
	if err = errors.Join(err, tmp.Chmod(mode), tmp.Close()); err != nil {
		return "", err
	}
	if !w.replace {
		// Link fails if the target appeared in the meantime. Not every file
		// system can link, so fall back to an exclusive create.
		if err := os.Link(tmp.Name(), w.target); err == nil {
			return "", nil
		}
		return "", create(w.target, w.entry.Content, mode)
	}
	old, err := os.ReadFile(w.target)
	if err != nil {
		return "", err
	}
	if backup, err = keep(w.target, old, mode); err != nil {
		return "", err
	}
	return backup, os.Rename(tmp.Name(), w.target)
}

func create(p string, content []byte, mode fs.FileMode) error {
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = f.Write(content)
	return errors.Join(err, f.Close())
}

// keep saves content next to p under a name that is still free.
func keep(p string, content []byte, mode fs.FileMode) (string, error) {
	name := p + backupSuffix
	for i := 2; i < 1000; i++ {
		err := create(name, content, mode)
		if err == nil {
			return name, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", err
		}
		name = fmt.Sprintf("%s%s-%d", p, backupSuffix, i)
	}
	return "", fmt.Errorf("too many backups of %s", p)
}

// inside refuses a directory that leads out of root through a link.
func inside(root, dir string) error {
	r, err1 := filepath.EvalSymlinks(root)
	d, err2 := filepath.EvalSymlinks(dir)
	if err := errors.Join(err1, err2); err != nil {
		return err
	}
	rel, err := filepath.Rel(r, d)
	if err != nil || !filepath.IsLocal(rel) {
		return fmt.Errorf("%s leads outside %s through a link", dir, root)
	}
	return nil
}

// private reports files that usually hold secrets.
func private(p string) bool {
	b := strings.ToLower(filepath.Base(p))
	return strings.HasPrefix(b, ".env") || strings.HasPrefix(b, "id_") || strings.HasSuffix(b, ".pem") || strings.HasSuffix(b, ".key")
}
