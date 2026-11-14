package dirmount

import (
	"encoding/binary"
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

// missingCallError is a call the kernel lacks. The calls need Linux 6.8.
type missingCallError struct {
	call string
}

func (e *missingCallError) Error() string {
	return fmt.Sprintf("the kernel lacks %s, dir changes need Linux 6.8 or later", e.call)
}

// callErr wraps the error of a call. ENOSYS becomes a missingCallError.
func callErr(call string, err error) error {
	if errors.Is(err, unix.ENOSYS) {
		return &missingCallError{call: call}
	}
	return fmt.Errorf("%s: %w", call, err)
}

// failRun turns a run-level error into a result.
func failRun(res Result, err error) Result {
	res.Err = err.Error()
	var m *missingCallError
	if errors.As(err, &m) {
		res.MissingCall = m.call
	}
	return res
}

func serve(req Request) Result {
	res := Result{Items: make([]ItemResult, len(req.Items))}
	for i, it := range req.Items {
		res.Items[i] = ItemResult{Path: it.Path, State: StateSkipped}
	}
	nsfd, err := unix.Open("/proc/"+strconv.Itoa(req.Pid)+"/ns/mnt", unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return failRun(res, fmt.Errorf("open the mount namespace of pid %d: %w", req.Pid, err))
	}
	defer unix.Close(nsfd)
	want := req.MntNS
	if req.Op == OpRecord {
		if want, err = nsID(nsfd); err != nil {
			return failRun(res, err)
		}
	}
	switch req.Op {
	case OpRecord:
		err = onThread(func() error { return record(nsfd, want, &res) })
	case OpAttach:
		err = onThread(func() error { return attach(nsfd, want, req.Items, &res) })
	case OpDetach:
		err = onThread(func() error { return detach(nsfd, want, req.Items, &res) })
	}
	if err != nil {
		return failRun(res, err)
	}
	return res
}

// onThread runs f on a fresh locked OS thread with its own fs info. The
// thread is never unlocked, so the Go runtime ends it when f returns. The
// namespace, root, cwd and umask changes of f end with it.
func onThread(f func() error) error {
	ch := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		// setns into a mount namespace needs fs info that no other
		// thread shares.
		if err := unix.Unshare(unix.CLONE_FS); err != nil {
			ch <- fmt.Errorf("unshare(CLONE_FS): %w", err)
			return
		}
		// Created dirs get exactly 0755.
		unix.Umask(0)
		ch <- f()
	}()
	return <-ch
}

func nsID(fd int) (uint64, error) {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return 0, fmt.Errorf("stat mount namespace: %w", err)
	}
	return st.Ino, nil
}

// enter joins the mount namespace nsfd on the current thread. It joins no
// other namespace. Then it checks that the thread is in the namespace
// want, before anything changes.
func enter(nsfd int, want uint64) error {
	// Opened before setns: /proc in the container is another procfs.
	self, err := unix.Open("/proc/thread-self/ns", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open own namespaces: %w", err)
	}
	defer unix.Close(self)
	if err := unix.Setns(nsfd, unix.CLONE_NEWNS); err != nil {
		return fmt.Errorf("cannot enter the mount namespace of the container, podman may have set up its namespace again since the start: setns: %w", err)
	}
	var st unix.Stat_t
	if err := unix.Fstatat(self, "mnt", &st, 0); err != nil {
		return fmt.Errorf("stat own mount namespace: %w", err)
	}
	if st.Ino != want {
		return fmt.Errorf("the mount namespace of the container is %d, not %d as recorded at start", st.Ino, want)
	}
	return nil
}

func openRoot() (int, error) {
	fd, err := unix.Open("/", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, fmt.Errorf("open /: %w", err)
	}
	return fd, nil
}

// walkResolve never follows a symlink or a /proc magic link and keeps each
// lookup inside the dir it starts from.
const walkResolve = unix.RESOLVE_IN_ROOT | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS

// walk opens path below root one name at a time and returns an O_PATH fd
// of the dir at the end. It follows mounts but no symlink. With create it
// makes missing dirs with mode 0755 on the way.
func walk(root int, path string, create bool) (int, error) {
	cur, err := unix.FcntlInt(uintptr(root), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return -1, fmt.Errorf("dup: %w", err)
	}
	// No O_NOFOLLOW: with it a symlink fails as "not a dir". Without it
	// RESOLVE_NO_SYMLINKS refuses the link with ELOOP.
	how := &unix.OpenHow{
		Flags:   unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC,
		Resolve: walkResolve,
	}
	for _, name := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		next, err := unix.Openat2(cur, name, how)
		if errors.Is(err, unix.ENOENT) && create {
			if err := unix.Mkdirat(cur, name, 0o755); err != nil && !errors.Is(err, unix.EEXIST) {
				unix.Close(cur)
				return -1, fmt.Errorf("walk %s: create %s: %w", path, name, err)
			}
			next, err = unix.Openat2(cur, name, how)
		}
		unix.Close(cur)
		if err != nil {
			return -1, walkErr(path, name, err)
		}
		cur = next
	}
	return cur, nil
}

func walkErr(path, name string, err error) error {
	switch {
	case errors.Is(err, unix.ENOSYS):
		return callErr("openat2", err)
	case errors.Is(err, unix.ELOOP):
		return fmt.Errorf("walk %s: %s is a symlink or a /proc magic link in the container", path, name)
	case errors.Is(err, unix.ENOTDIR):
		return fmt.Errorf("walk %s: %s is not a dir in the container", path, name)
	}
	return fmt.Errorf("walk %s: %s: %w", path, name, err)
}

// mountOf returns the unique mount id of the mount fd is on and whether fd
// is the root of that mount.
func mountOf(fd int) (uint64, bool, error) {
	var st unix.Statx_t
	err := unix.Statx(fd, "", unix.AT_EMPTY_PATH, unix.STATX_MNT_ID_UNIQUE, &st)
	if err != nil {
		return 0, false, callErr("statx", err)
	}
	if st.Mask&unix.STATX_MNT_ID_UNIQUE == 0 {
		return 0, false, &missingCallError{call: "statx STATX_MNT_ID_UNIQUE"}
	}
	if st.Attributes_mask&unix.STATX_ATTR_MOUNT_ROOT == 0 {
		return 0, false, &missingCallError{call: "statx STATX_ATTR_MOUNT_ROOT"}
	}
	return st.Mnt_id, st.Attributes&unix.STATX_ATTR_MOUNT_ROOT != 0, nil
}

// statmount layout, see include/uapi/linux/mount.h.
const (
	statmountMntPoint   = 0x10 // STATMOUNT_MNT_POINT
	statmountOffMask    = 8
	statmountOffMntPt   = 108
	statmountOffStrings = 512
)

// errMountGone means the kernel does not know the mount id in this mount
// namespace.
var errMountGone = errors.New("mount gone")

// mountPoint asks the kernel for the mount point of a mount id, relative
// to the root of the thread.
func mountPoint(id uint64) (string, error) {
	req := struct {
		size  uint32
		spare uint32
		mntID uint64
		param uint64
	}{size: unix.MNT_ID_REQ_SIZE_VER0, mntID: id, param: statmountMntPoint}
	buf := make([]byte, 4096)
	for {
		_, _, e := unix.Syscall6(unix.SYS_STATMOUNT, uintptr(unsafe.Pointer(&req)),
			uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0, 0, 0)
		runtime.KeepAlive(&req)
		if e == unix.EOVERFLOW && len(buf) < maxMessage {
			buf = make([]byte, 2*len(buf))
			continue
		}
		if e == unix.ENOENT {
			return "", errMountGone
		}
		if e != 0 {
			return "", callErr("statmount", e)
		}
		break
	}
	return parseStatmount(buf)
}

func parseStatmount(buf []byte) (string, error) {
	if len(buf) < statmountOffStrings {
		return "", errors.New("statmount: short answer")
	}
	size := binary.NativeEndian.Uint32(buf[0:])
	mask := binary.NativeEndian.Uint64(buf[statmountOffMask:])
	if mask&statmountMntPoint == 0 {
		return "", errors.New("statmount: no mount point in the answer")
	}
	if int(size) > len(buf) || size < statmountOffStrings {
		return "", errors.New("statmount: bad size in the answer")
	}
	off := statmountOffStrings + int(binary.NativeEndian.Uint32(buf[statmountOffMntPt:]))
	if off >= int(size) {
		return "", errors.New("statmount: bad mount point offset in the answer")
	}
	s := buf[off:size]
	end := 0
	for end < len(s) && s[end] != 0 {
		end++
	}
	if end == len(s) {
		return "", errors.New("statmount: mount point not terminated")
	}
	return string(s[:end]), nil
}

// probe checks the calls that a later attach or detach needs, so a record
// on an old kernel fails and names the call.
func probe(root int) error {
	id, _, err := mountOf(root)
	if err != nil {
		return err
	}
	if _, err := mountPoint(id); err != nil {
		return err
	}
	how := &unix.OpenHow{Flags: unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: walkResolve}
	fd, err := unix.Openat2(root, ".", how)
	if err != nil {
		return callErr("openat2", err)
	}
	unix.Close(fd)
	return nil
}

func record(nsfd int, want uint64, res *Result) error {
	if err := enter(nsfd, want); err != nil {
		return err
	}
	res.MntNS = want
	root, err := openRoot()
	if err != nil {
		return err
	}
	defer unix.Close(root)
	if err := probe(root); err != nil {
		return err
	}
	for i := range res.Items {
		it := &res.Items[i]
		id, err := mountRootAt(root, it.Path)
		if err != nil {
			var m *missingCallError
			if errors.As(err, &m) {
				return err
			}
			it.State, it.Err = StateFailed, err.Error()
			continue
		}
		it.State, it.MountID = StateRecorded, id
	}
	return nil
}

// mountRootAt walks path without creating anything. The fd at the end
// must be the root of a mount.
func mountRootAt(root int, path string) (uint64, error) {
	fd, err := walk(root, path, false)
	if err != nil {
		return 0, err
	}
	defer unix.Close(fd)
	id, isRoot, err := mountOf(fd)
	if err != nil {
		return 0, err
	}
	if !isRoot {
		return 0, fmt.Errorf("%s is not the root of a mount in the container", path)
	}
	return id, nil
}

func attach(nsfd int, want uint64, items []Item, res *Result) error {
	// Clone all dirs first, in podman's namespace.
	trees := make([]int, 0, len(res.Items))
	defer func() {
		for _, fd := range trees {
			unix.Close(fd)
		}
	}()
	for _, it := range items {
		fd, err := unix.OpenTree(unix.AT_FDCWD, it.Path, unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC|unix.AT_RECURSIVE)
		if err != nil {
			return fmt.Errorf("clone %s: %w", it.Path, callErr("open_tree", err))
		}
		trees = append(trees, fd)
		if it.ReadOnly {
			if err := setReadOnly(fd); err != nil {
				return fmt.Errorf("make %s read-only: %w", it.Path, err)
			}
		}
	}
	if err := enter(nsfd, want); err != nil {
		return err
	}
	res.MntNS = want
	root, err := openRoot()
	if err != nil {
		return err
	}
	defer unix.Close(root)
	for i := range res.Items {
		it := &res.Items[i]
		var err error
		if items[i].Project == nil {
			it.MountID, err = attachOne(root, trees[i], it.Path)
		} else {
			it.MountID, it.ProjectMountID, err = attachOver(root, trees[i], it.Path, *items[i].Project)
		}
		if err == nil {
			it.State = StateMounted
			continue
		}
		var m *missingCallError
		if errors.As(err, &m) && i == 0 && it.MountID == 0 {
			return err
		}
		it.State, it.Err = StateFailed, err.Error()
		if it.MountID != 0 {
			// attachOver attached the dir and could not undo it.
			it.State = StateMounted
		}
		undo(trees[:i], res.Items[:i])
		break
	}
	return nil
}

// setReadOnly makes the detached clone tree read-only, recursively. The
// call changes the whole tree or nothing. The check of the top mount
// backs it up, so a failure never leaves a writable clone to attach.
func setReadOnly(tree int) error {
	attr := &unix.MountAttr{Attr_set: unix.MOUNT_ATTR_RDONLY}
	if err := unix.MountSetattr(tree, "", unix.AT_EMPTY_PATH|unix.AT_RECURSIVE, attr); err != nil {
		return callErr("mount_setattr", err)
	}
	var st unix.Statfs_t
	if err := unix.Fstatfs(tree, &st); err != nil {
		return fmt.Errorf("statfs: %w", err)
	}
	if st.Flags&unix.ST_RDONLY == 0 {
		return errors.New("the clone is still writable")
	}
	return nil
}

// attachOver attaches the dir at path with the project clone on top. It
// clones the current project mount first, found by its id with the
// checks of a detach, because the dir hides it once attached. Then it
// attaches the dir and the project clone at the project path. When the
// project clone fails, it detaches the dir again. It returns the id of
// the dir only while the dir stays attached.
func attachOver(root, tree int, path string, proj Project) (uint64, uint64, error) {
	pfd, _, err := findMount(root, proj.MountID)
	if errors.Is(err, errMountGone) {
		return 0, 0, fmt.Errorf("project %s: mount %d is gone", proj.Path, proj.MountID)
	}
	if err != nil {
		return 0, 0, fmt.Errorf("project %s: %w", proj.Path, err)
	}
	clone, err := unix.OpenTree(pfd, "", unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC|unix.AT_RECURSIVE|unix.AT_EMPTY_PATH)
	unix.Close(pfd)
	if err != nil {
		return 0, 0, fmt.Errorf("clone project %s: %w", proj.Path, callErr("open_tree", err))
	}
	defer unix.Close(clone)
	id, err := attachOne(root, tree, path)
	if err != nil {
		return 0, 0, err
	}
	pid, err := attachOne(root, clone, proj.Path)
	if err == nil {
		return id, pid, nil
	}
	err = fmt.Errorf("project %s: %w", proj.Path, err)
	// The clone is not attached. The detach of the dir has nothing on
	// top to take along.
	if uerr := detachFd(tree, id); uerr != nil {
		return id, 0, fmt.Errorf("%w, undo: %v", err, uerr)
	}
	return 0, 0, err
}

// attachOne walks to path, creating missing dirs, and attaches the clone
// onto the fd at the end of the walk. The path is not resolved again.
func attachOne(root, tree int, path string) (uint64, error) {
	// The id is read before the move, so a failed read leaves nothing
	// attached. The clone keeps its unique id through the move.
	id, _, err := mountOf(tree)
	if err != nil {
		return 0, fmt.Errorf("read the mount id of %s: %w", path, err)
	}
	target, err := walk(root, path, true)
	if err != nil {
		return 0, err
	}
	defer unix.Close(target)
	err = unix.MoveMount(tree, "", target, "", unix.MOVE_MOUNT_F_EMPTY_PATH|unix.MOVE_MOUNT_T_EMPTY_PATH)
	if err != nil {
		return 0, callErr("move_mount", err)
	}
	return id, nil
}

// undo detaches the mounts of this run again, newest first, through the
// fds of their clones.
func undo(trees []int, items []ItemResult) {
	for j := len(items) - 1; j >= 0; j-- {
		if err := detachFd(trees[j], items[j].MountID); err != nil {
			items[j].Err = "undo: " + err.Error()
			continue
		}
		items[j].State = StateUndone
		items[j].ProjectMountID = 0
	}
}

// detachFd checks that fd is the root of mount id and then detaches that
// mount lazily.
func detachFd(fd int, id uint64) error {
	got, isRoot, err := mountOf(fd)
	if err != nil {
		return err
	}
	if !isRoot || got != id {
		return fmt.Errorf("the dir is not the root of mount %d, nothing changed", id)
	}
	// umount2 takes no fd. "." after fchdir is the dir of fd itself.
	if err := unix.Fchdir(fd); err != nil {
		return fmt.Errorf("fchdir: %w", err)
	}
	if err := unix.Unmount(".", unix.MNT_DETACH|unix.UMOUNT_NOFOLLOW); err != nil {
		return fmt.Errorf("umount2 MNT_DETACH: %w", err)
	}
	return nil
}

func detach(nsfd int, want uint64, reqItems []Item, res *Result) error {
	if err := enter(nsfd, want); err != nil {
		return err
	}
	res.MntNS = want
	root, err := openRoot()
	if err != nil {
		return err
	}
	defer unix.Close(root)
	for i := range res.Items {
		it := &res.Items[i]
		id := reqItems[i].MountID
		it.MountID = id
		state, err := detachOne(root, id)
		if err != nil {
			var m *missingCallError
			if errors.As(err, &m) && i == 0 {
				return err
			}
			it.State, it.Err = StateFailed, err.Error()
			break
		}
		it.State = state
	}
	return nil
}

// detachOne finds the mount by its id and detaches it through the fd of
// the walk.
func detachOne(root int, id uint64) (State, error) {
	fd, path, err := findMount(root, id)
	if errors.Is(err, errMountGone) {
		return StateGone, nil
	}
	if err != nil {
		return "", err
	}
	defer unix.Close(fd)
	// findMount checked the fd. detachFd checks it again right before the
	// detach.
	if err := detachFd(fd, id); err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	return StateRemoved, nil
}

// findMount asks the kernel for the mount point of mount id, walks there
// and returns the fd at the end of the walk. The fd must be the root of
// that mount. It also returns the mount point. errMountGone means the
// kernel no longer knows the id.
func findMount(root int, id uint64) (int, string, error) {
	path, err := mountPoint(id)
	if err != nil {
		return -1, "", err
	}
	if path == "/" {
		return -1, "", fmt.Errorf("mount %d is the root of the container, nothing changed", id)
	}
	fd, err := walk(root, path, false)
	if err != nil {
		return -1, "", err
	}
	got, isRoot, err := mountOf(fd)
	if err == nil && (!isRoot || got != id) {
		err = fmt.Errorf("the dir is not the root of mount %d, nothing changed", id)
	}
	if err != nil {
		unix.Close(fd)
		return -1, "", fmt.Errorf("%s: %w", path, err)
	}
	return fd, path, nil
}
