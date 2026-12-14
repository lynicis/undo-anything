package tx

import (
	"crypto/sha1" // #nosec G505 -- Required to compare blob IDs in SHA-1 Git repositories.
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/lynicis/undoanything/internal/domain"
	"github.com/lynicis/undoanything/internal/gitx"
	"golang.org/x/sys/unix"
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
	dirFD, err := unix.Open(w.Repo.Root, flags, 0)
	if err != nil {
		return -1, "", err
	}
	for _, name := range parts[:len(parts)-1] {
		next, err := unix.Openat(dirFD, name, flags, 0)
		if !create && errors.Is(err, unix.ENOENT) {
			// Keep the closest existing ancestor for the device check.
			return dirFD, "", nil
		}
		if create && errors.Is(err, unix.ENOENT) {
			if err = unix.Mkdirat(dirFD, name, 0755); err == nil {
				err = unix.Fsync(dirFD)
			}
			if err == nil {
				next, err = unix.Openat(dirFD, name, flags, 0)
			}
		}
		_ = unix.Close(dirFD) // No pending writes; directory creation is synced above.
		if err != nil {
			return -1, "", err
		}
		dirFD = next
	}
	return dirFD, parts[len(parts)-1], nil
}
func check(fd int, name string, old domain.Entry) (os.FileMode, error) {
	fileFD, err := unix.Openat(fd, name, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if errors.Is(err, unix.ENOENT) && old.OID == "" {
		// Git records executability but not who was allowed to read the file.
		return 0600, nil
	}
	if err != nil {
		return 0, fmt.Errorf("%w: %s: %v", ErrChanged, name, err)
	}
	file := os.NewFile(uintptr(fileFD), name)
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() || gitx.Mode(info) != old.Mode {
		return 0, fmt.Errorf("%w: %s", ErrChanged, name)
	}
	var digest hash.Hash
	if len(old.OID) == 64 {
		digest = sha256.New()
	} else {
		digest = sha1.New() // #nosec G401 -- Match Git's blob ID format, not an authentication digest.
	}
	fmt.Fprintf(digest, "blob %d\x00", info.Size())
	if _, err := io.Copy(digest, file); err != nil {
		return 0, err
	}
	if fmt.Sprintf("%x", digest.Sum(nil)) != old.OID {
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
	for _, change := range changes {
		for _, path := range staged {
			if change.Path == path ||
				strings.HasPrefix(change.Path, path+"/") || strings.HasPrefix(path, change.Path+"/") {
				return fmt.Errorf("%w: %s", ErrIndex, path)
			}
		}
		if err := w.checkPath(change, &payload); err != nil {
			return err
		}
	}
	return w.Repo.CheckCoverage(changes, w.Limit)
}

func (w Writer) checkPath(change domain.Change, payload *unix.Stat_t) error {
	dirFD, name, err := w.parent(change.Path, false)
	if err != nil {
		return fmt.Errorf("%w: %s: %v", ErrChanged, change.Path, err)
	}
	defer unix.Close(dirFD)
	// Even a deletion must be recoverable by installing a payload here.
	var parent unix.Stat_t
	if err := unix.Fstat(dirFD, &parent); err != nil {
		return err
	}
	if parent.Dev != payload.Dev {
		return fmt.Errorf("cannot restore %q from Git directory: %w", change.Path, unix.EXDEV)
	}
	if name != "" || change.Old.OID != "" {
		_, err := check(dirFD, name, change.Old)
		return err
	}
	return nil
}

func (w Writer) write(change domain.Change) error {
	dirFD, name, err := w.parent(change.Path, change.New.OID != "")
	if err != nil {
		return fmt.Errorf("%w: %q: %v", ErrChanged, change.Path, err)
	}
	defer unix.Close(dirFD)
	if change.New.OID != "" {
		return w.replace(dirFD, name, change)
	}
	if _, err := check(dirFD, name, change.Old); err != nil {
		return err
	}
	if err := unix.Unlinkat(dirFD, name, 0); err != nil {
		return err
	}
	return w.syncChange(dirFD, change.Path)
}

func (w Writer) replace(dirFD int, name string, change domain.Change) error {
	data, err := w.Repo.Blob(change.New.OID)
	if err != nil {
		return err
	}
	perm, err := check(dirFD, name, change.Old)
	if err != nil {
		return err
	}
	if change.New.Mode != change.Old.Mode {
		perm &^= 0111
		if change.New.Mode == "100755" {
			perm |= (perm&0444)>>2 | 0100
		}
	}
	file, err := os.CreateTemp(w.Repo.Data, "payload-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := writePayload(file, data, perm); err != nil {
		return err
	}
	w.event("temp:" + change.Path)
	if _, err = check(dirFD, name, change.Old); err != nil {
		return err
	}
	if change.Old.OID == "" {
		// linkat, unlike rename, cannot overwrite an unexpected new file.
		err = unix.Linkat(unix.AT_FDCWD, file.Name(), dirFD, name, 0)
	} else {
		err = unix.Renameat(unix.AT_FDCWD, file.Name(), dirFD, name)
	}
	if err != nil {
		return fmt.Errorf("install %s: %w", filepath.Base(change.Path), err)
	}
	return w.syncChange(dirFD, change.Path)
}

func writePayload(file *os.File, data []byte, perm os.FileMode) error {
	_, err := file.Write(data)
	if err == nil {
		err = file.Chmod(perm)
	}
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	return err
}

func (w Writer) syncChange(dirFD int, path string) error {
	w.event("write:" + path)
	if err := unix.Fsync(dirFD); err != nil {
		return err
	}
	w.event("sync:" + path)
	return nil
}
