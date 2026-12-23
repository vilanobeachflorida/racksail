package linux

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"path"
	"time"

	"golang.org/x/sys/unix"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// subvolumeCalls asks the kernel about subvolumes. The btrfs program lists
// them too, but prints their names as they are, line breaks and all, so
// whoever may make a subvolume could have such a list say anything of others.
type subvolumeCalls interface {
	// at describes the subvolume whose top an open directory is, but for its
	// path. It reports false for any other directory.
	at(dir *fdDir) (system.Subvolume, bool, error)
	// all lists the subvolumes of the filesystem an open directory is on, in
	// the order of their IDs.
	all(dir *fdDir) ([]nestedSubvolume, error)
}

// nestedSubvolume is a subvolume with the ID of the one it is in. Its path is
// from the top of that one.
type nestedSubvolume struct {
	system.Subvolume
	in uint64
}

const (
	// topLevelID is the ID of the subvolume at the top of every filesystem,
	// which all others are in.
	topLevelID = 5
	// firstID is that of the first subvolume anyone makes, and also the inode
	// number of the top directory of each.
	firstID = 256
	// maxPath is how long a path can be that Linux takes.
	maxPath = 4095
)

// fromTop returns the paths of subvolumes from the top of their filesystem, by
// their IDs. It leaves out those too deep for any path.
func fromTop(all []nestedSubvolume) map[uint64]string {
	in := map[uint64][]nestedSubvolume{}
	for _, sv := range all {
		in[sv.in] = append(in[sv.in], sv)
	}
	out := map[uint64]string{topLevelID: "/"}
	for ids := []uint64{topLevelID}; len(ids) > 0; ids = ids[1:] {
		for _, sv := range in[ids[0]] {
			if full := path.Join(out[ids[0]], sv.Path); len(full) <= maxPath {
				out[sv.ID] = full
				ids = append(ids, sv.ID)
			}
		}
	}
	return out
}

// subvolumeInfo is what the kernel tells about the subvolume a file is in, its
// struct btrfs_ioctl_get_subvol_info_args.
type subvolumeInfo struct {
	ID                                       uint64
	Name                                     [256]byte
	In, Dir, Generation, Flags               uint64
	UUID, ParentUUID, ReceivedUUID           [16]byte
	Changed, Created, Sent, Received         uint64 // the transactions
	ChangedAt, CreatedAt, SentAt, ReceivedAt subvolumeTime
	_                                        [8]uint64
}

type subvolumeTime struct {
	Sec  uint64
	Nsec uint32
}

func (i *subvolumeInfo) subvolume() system.Subvolume {
	return describe(i.ID, i.Flags, i.UUID, i.ParentUUID, i.ReceivedUUID, i.CreatedAt)
}

func describe(id, flags uint64, uuid, parent, received [16]byte, created subvolumeTime) system.Subvolume {
	sv := system.Subvolume{
		ID: id, UUID: subvolumeUUID(uuid), ParentUUID: subvolumeUUID(parent), ReceivedUUID: subvolumeUUID(received),
		ReadOnly: flags&1 != 0,
	}
	if created.Sec > 0 {
		sv.CreatedAt = time.Unix(int64(created.Sec), int64(created.Nsec)).UTC()
	}
	return sv
}

// subvolumeUUID writes a UUID the way btrfs does, and none as nothing.
func subvolumeUUID(id [16]byte) string {
	if id == ([16]byte{}) {
		return ""
	}
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
}

// treeSearch asks for a part of one of a filesystem's trees. It is the
// kernel's struct btrfs_ioctl_search_args.
type treeSearch struct {
	Tree, MinID, MaxID, MinOffset, MaxOffset, MinGeneration, MaxGeneration uint64
	MinType, MaxType, Num                                                  uint32
	_                                                                      uint32
	_                                                                      [4]uint64
	Found                                                                  [4096 - 104]byte
}

// dirLookup asks for the path of a directory from the top of the subvolume it
// is in, with a slash at its end. It is the kernel's struct
// btrfs_ioctl_ino_lookup_args.
type dirLookup struct {
	In, Dir uint64
	Path    [4096 - 16]byte
}

// The tree that has every other one in it, and the types of the items it has
// of a subvolume: what describes it, and where it is.
const (
	rootTree     = 1
	rootItem     = 132
	rootBackward = 144
)

// readSubvolumes lists the subvolumes of a filesystem from the tree that has
// them all, by the kernel's calls for searching a tree and for looking up
// where a directory is.
func readSubvolumes(search func(*treeSearch) error, lookup func(*dirLookup) error) ([]nestedSubvolume, error) {
	short := errors.New("the kernel's answer ends too early")
	var out []nestedSubvolume
	var sv nestedSubvolume
	args := treeSearch{Tree: rootTree, MinID: firstID, MaxID: math.MaxUint64 - firstID + 1, MaxOffset: math.MaxUint64, MaxGeneration: math.MaxUint64, MinType: rootItem, MaxType: rootBackward}
	for {
		// The kernel returns as many of these as fit.
		args.Num = 4096
		if err := search(&args); err != nil {
			return nil, err
		}
		if args.Num == 0 {
			return out, nil
		}
		found := args.Found[:]
		for range args.Num {
			// Its struct btrfs_ioctl_search_header, and then the item.
			if len(found) < 32 || uint64(len(found)-32) < uint64(binary.NativeEndian.Uint32(found[28:])) {
				return nil, short
			}
			id, offset, kind := binary.NativeEndian.Uint64(found[8:]), binary.NativeEndian.Uint64(found[16:]), binary.NativeEndian.Uint32(found[24:])
			end := 32 + binary.NativeEndian.Uint32(found[28:])
			item := found[32:end]
			found = found[end:]
			args.MinID, args.MinType, args.MinOffset = id, kind, offset+1
			if args.MinOffset == 0 {
				args.MinType++
			}
			switch {
			case kind == rootItem:
				// Its struct btrfs_root_item, which ended before the UUIDs
				// until Linux 3.6.
				var root [351]byte
				copy(root[:], item)
				sv.Subvolume = describe(id, binary.LittleEndian.Uint64(root[208:]), [16]byte(root[247:]), [16]byte(root[263:]), [16]byte(root[279:]),
					subvolumeTime{Sec: binary.LittleEndian.Uint64(root[339:]), Nsec: binary.LittleEndian.Uint32(root[347:])})
			case kind == rootBackward && sv.ID == id:
				// Its struct btrfs_root_ref, and then the name.
				if len(item) < 18 {
					return nil, short
				}
				at := dirLookup{In: offset, Dir: binary.LittleEndian.Uint64(item)}
				err := lookup(&at)
				if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ENAMETOOLONG) {
					// It went meanwhile, or is deeper than any path goes.
					continue
				}
				if err != nil {
					return nil, err
				}
				sv.in, sv.Path = offset, unix.ByteSliceToString(at.Path[:])+string(item[18:])
				out = append(out, sv)
			}
		}
	}
}
