package linux

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

const progCryptsetup = "/usr/sbin/cryptsetup"

type crypt struct{ h *host }

// lsblkVolume is a block device as lsblk lists it for the containers.
type lsblkVolume struct {
	Name        string        `json:"name"`
	KName       string        `json:"kname"`
	Path        string        `json:"path"`
	Type        string        `json:"type"`
	Size        any           `json:"size"`
	FSType      *string       `json:"fstype"`
	Label       *string       `json:"label"`
	UUID        *string       `json:"uuid"`
	RO          any           `json:"ro"`
	MountPoints []*string     `json:"mountpoints"`
	Children    []lsblkVolume `json:"children"`
}

// parseContainers finds the open LUKS containers in lsblk's tree: each is
// a crypt device below the disk or partition it is on.
func parseContainers(data []byte) ([]system.CryptContainer, error) {
	var doc struct {
		BlockDevices []lsblkVolume `json:"blockdevices"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("reading lsblk output: %w", err)
	}
	out := []system.CryptContainer{}
	var walk func(parent lsblkVolume, devices []lsblkVolume)
	walk = func(parent lsblkVolume, devices []lsblkVolume) {
		for _, d := range devices {
			if d.Type == "crypt" && parent.Path != "" {
				out = append(out, system.CryptContainer{
					Name: d.Name, Device: parent.Path, ReadOnly: flexBool(d.RO),
					Volume: system.Disk{
						Name: d.KName, Path: d.Path, ByID: system.CryptByID(d.Name), SizeBytes: flexInt(d.Size), Transport: "crypt",
						FSType: deref(d.FSType), Label: deref(d.Label), UUID: deref(d.UUID), MountPoints: mountPoints(d.MountPoints),
					},
				})
			}
			walk(d, d.Children)
		}
	}
	walk(lsblkVolume{}, doc.BlockDevices)
	return out, nil
}

func (c *crypt) Containers(ctx context.Context) ([]system.CryptContainer, error) {
	out, err := c.h.exec(ctx, progLsblk, "--json", "--bytes", "--output", "NAME,KNAME,PATH,TYPE,SIZE,FSTYPE,LABEL,UUID,RO,MOUNTPOINTS")
	if err != nil {
		return nil, wrap("listing the open encrypted volumes", err)
	}
	return parseContainers(out)
}

func checkCrypt(device, name string, key []byte) error {
	if err := checkDevice(device); err != nil {
		return err
	}
	if name != "" && !system.ValidCryptName(name) {
		return fmt.Errorf("encrypted volume name %q: %w", name, system.ErrInvalid)
	}
	return system.CheckCryptKey(key)
}

func (c *crypt) Open(ctx context.Context, device, name string, key []byte, readOnly bool) error {
	if err := checkCrypt(device, name, key); err != nil {
		return err
	}
	args := []string{"open", "--type", "luks", "--key-file=-"}
	if readOnly {
		args = append(args, "--readonly")
	}
	_, err := c.h.execInput(ctx, key, progCryptsetup, append(args, device, name)...)
	return wrap("opening the encrypted disk "+device, err)
}

func (c *crypt) Close(ctx context.Context, name string) error {
	if !system.ValidCryptName(name) {
		return fmt.Errorf("encrypted volume name %q: %w", name, system.ErrInvalid)
	}
	_, err := c.h.exec(ctx, progCryptsetup, "close", name)
	return wrap("closing the encrypted volume "+name, err)
}

// keyRefused is how cryptsetup says no key slot opens with a key.
const keyRefused = 2

func (c *crypt) Opens(ctx context.Context, device string, key []byte) (bool, error) {
	if err := checkCrypt(device, "", key); err != nil {
		return false, err
	}
	_, err := c.h.execInput(ctx, key, progCryptsetup, "open", "--test-passphrase", "--type", "luks", "--key-file=-", device)
	var exit *system.ExitError
	if errors.As(err, &exit) && exit.ExitCode == keyRefused {
		return false, nil
	}
	return err == nil, wrap("trying the key of "+device, err)
}

func (c *crypt) Format(ctx context.Context, device string, key []byte) error {
	if err := checkCrypt(device, "", key); err != nil {
		return err
	}
	if _, err := c.h.execInput(ctx, key, progCryptsetup, "luksFormat", "--type", "luks2", "--batch-mode", "--key-file=-", device); err != nil {
		return wrap("encrypting "+device, err)
	}
	return wrap("waiting for the encrypted volume on "+device, c.h.settle(ctx))
}
