package tx

import (
	"crypto/sha1"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
	"undoanything/internal/domain"
	"undoanything/internal/gitx"
)

var ErrChanged = errors.New("concurrent write or path collision")
var ErrIndex = errors.New("staged changes in affected path")

// Hold a directory descriptor across validation and rename. Never resolve an
// intermediate path through a symlink, even if swapped in during application.
func (w Writer) parent(p string, create bool) (int, string, error) {
	if !gitx.ValidPath(p) {
		return -1, "", fmt.Errorf("invalid path %q", p)
	}
	parts := strings.Split(p, "/")
	flags := unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_DIRECTORY
	fd, err := unix.Open(w.Repo.Root, flags, 0)
	if err != nil {
		return -1, "", err
	}
	for _, name := range parts[:len(parts)-1] {
		next, err := unix.Openat(fd, name, flags, 0)
		if !create && errors.Is(err, unix.ENOENT) {
			// Keep the closest existing ancestor for the device check.
			return fd, "", nil
		}
		if create && errors.Is(err, unix.ENOENT) {
			if err = unix.Mkdirat(fd, name, 0755); err == nil {
				err = unix.Fsync(fd)
			}
			if err == nil {
				next, err = unix.Openat(fd, name, flags, 0)
			}
		}
		unix.Close(fd)
		if err != nil {
			return -1, "", err
		}
		fd = next
	}
	return fd, parts[len(parts)-1], nil
}
func check(fd int, name string, old domain.Entry) (os.FileMode, error) {
	f, err := unix.Openat(fd, name, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if errors.Is(err, unix.ENOENT) && old.OID == "" {
		// Git records executability but not who was allowed to read the file.
		return 0600, nil
	}
	if err != nil {
		return 0, fmt.Errorf("%w: %s: %v", ErrChanged, name, err)
	}
	file := os.NewFile(uintptr(f), name)
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() || gitx.Mode(info) != old.Mode {
		return 0, fmt.Errorf("%w: %s", ErrChanged, name)
	}
	var h hash.Hash = sha1.New()
	if len(old.OID) == 64 {
		h = sha256.New()
	}
	fmt.Fprintf(h, "blob %d\x00", info.Size())
	if _, err := io.Copy(h, file); err != nil {
		return 0, err
	}
	if fmt.Sprintf("%x", h.Sum(nil)) != old.OID {
		return 0, fmt.Errorf("%w: %s", ErrChanged, name)
	}
	return info.Mode().Perm(), nil
}

func (w Writer) Check(changes []domain.Change) error {
	var payload unix.Stat_t
	if err := unix.Stat(w.Repo.Data, &payload); err != nil {
		return err
	}
	staged, err := w.Repo.Staged()
	if err != nil {
		return err
	}
	for _, c := range changes {
		for _, p := range staged {
			if c.Path == p || strings.HasPrefix(c.Path, p+"/") || strings.HasPrefix(p, c.Path+"/") {
				return fmt.Errorf("%w: %s", ErrIndex, p)
			}
		}
		fd, name, err := w.parent(c.Path, false)
		if err != nil {
			return fmt.Errorf("%w: %s: %v", ErrChanged, c.Path, err)
		}
		// Even a deletion must be recoverable by installing a payload here.
		var parent unix.Stat_t
		if err = unix.Fstat(fd, &parent); err == nil {
			if parent.Dev != payload.Dev {
				err = fmt.Errorf("cannot restore %q from Git directory: %w", c.Path, unix.EXDEV)
			} else if name != "" || c.Old.OID != "" {
				_, err = check(fd, name, c.Old)
			}
		}
		unix.Close(fd)
		if err != nil {
			return err
		}
	}
	return w.Repo.CheckCoverage(changes, w.Limit)
}
func (w Writer) write(c domain.Change) error {
	fd, name, err := w.parent(c.Path, c.New.OID != "")
	if err != nil {
		return fmt.Errorf("%w: %q: %v", ErrChanged, c.Path, err)
	}
	defer unix.Close(fd)
	if c.New.OID == "" {
		if _, err := check(fd, name, c.Old); err != nil {
			return err
		}
		if err := unix.Unlinkat(fd, name, 0); err != nil {
			return err
		}
	} else {
		data, err := w.Repo.Blob(c.New.OID)
		if err != nil {
			return err
		}
		perm, err := check(fd, name, c.Old)
		if err != nil {
			return err
		}
		if c.New.Mode != c.Old.Mode {
			perm &^= 0111
			if c.New.Mode == "100755" {
				perm |= (perm&0444)>>2 | 0100
			}
		}
		f, err := os.CreateTemp(w.Repo.Data, "payload-*")
		if err != nil {
			return err
		}
		defer os.Remove(f.Name())
		if _, err = f.Write(data); err == nil {
			err = f.Chmod(perm)
		}
		if err == nil {
			err = f.Sync()
		}
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
		w.event("temp:" + c.Path)
		if _, err = check(fd, name, c.Old); err != nil {
			return err
		}
		if c.Old.OID == "" {
			// linkat, unlike rename, cannot overwrite an unexpected new file.
			err = unix.Linkat(unix.AT_FDCWD, f.Name(), fd, name, 0)
		} else {
			err = unix.Renameat(unix.AT_FDCWD, f.Name(), fd, name)
		}
		if err != nil {
			return fmt.Errorf("install %s: %w", filepath.Base(c.Path), err)
		}
	}
	w.event("write:" + c.Path)
	if err := unix.Fsync(fd); err != nil {
		return err
	}
	w.event("sync:" + c.Path)
	return nil
}
