package proxmox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// ErrNoLocalStorage means a node exposes no active, node-local storage that can
// hold VM images. Either its guests live on shared storage, or the API token
// lacks Datastore.Audit: Proxmox silently filters storages the token may not
// see instead of returning 403, so the two are indistinguishable here.
var ErrNoLocalStorage = errors.New("no node-local VM image storage visible")

// Guest identifies one VM ("qemu") or container ("lxc") on a node.
type Guest struct {
	Kind string
	VMID int
}

// NodeDisk is a node's VM disk capacity and how much of it guests have claimed.
type NodeDisk struct {
	TotalBytes     int64
	AllocatedBytes int64
}

// NodeDisk reports the node's node-local VM image storage, and how much of it
// is allocated to the given guests.
//
// Neither figure is available from the cheaper listings. /nodes reports maxdisk
// for the root filesystem, which is usually not where guests live, and the
// guest lists report maxdisk for the boot disk only (zero when the boot disk
// can't be determined). Both sides therefore come from the same set of
// storages: total is their size, and only disks placed on them are charged.
//
// Shared storage is left out because every node would claim the same bytes.
// Any lookup failure is an error: a partial sum would understate allocation and
// let the scheduler oversell the node.
func (c *Client) NodeDisk(ctx context.Context, node string, guests []Guest) (NodeDisk, error) {
	var disk NodeDisk
	base := "/api2/json/nodes/" + url.PathEscape(node)

	var storages struct {
		Data []struct {
			Storage string `json:"storage"`
			Content string `json:"content"`
			Active  int    `json:"active"`
			Enabled int    `json:"enabled"`
			Shared  int    `json:"shared"`
			Total   int64  `json:"total"`
		} `json:"data"`
	}
	if err := c.getJSON(ctx, base+"/storage", &storages); err != nil {
		return NodeDisk{}, err
	}
	counted := map[string]bool{}
	for _, s := range storages.Data {
		if s.Active != 1 || s.Enabled != 1 || s.Shared == 1 || !hasContent(s.Content, "images") {
			continue
		}
		counted[s.Storage] = true
		disk.TotalBytes += s.Total
	}
	if len(counted) == 0 {
		return NodeDisk{}, fmt.Errorf("proxmox: node %s: %w", node, ErrNoLocalStorage)
	}

	for _, g := range guests {
		var cfg struct {
			Data map[string]json.RawMessage `json:"data"`
		}
		if err := c.getJSON(ctx, fmt.Sprintf("%s/%s/%d/config", base, g.Kind, g.VMID), &cfg); err != nil {
			return NodeDisk{}, err
		}
		for key, raw := range cfg.Data {
			var value string
			if !diskKey.MatchString(key) || json.Unmarshal(raw, &value) != nil {
				continue
			}
			storage, size, err := parseDisk(value)
			if err != nil {
				return NodeDisk{}, fmt.Errorf("proxmox: node %s: guest %d: %s: %w", node, g.VMID, key, err)
			}
			if counted[storage] {
				disk.AllocatedBytes += size
			}
		}
	}
	return disk, nil
}

func hasContent(list, want string) bool {
	for _, c := range strings.Split(list, ",") {
		if strings.TrimSpace(c) == want {
			return true
		}
	}
	return false
}

// diskKey matches the guest config keys that hold a volume: VM drives, and
// container root/mount points.
var diskKey = regexp.MustCompile(`^((scsi|virtio|sata|ide|efidisk|tpmstate|mp)\d+|rootfs)$`)

// parseDisk extracts the storage name and allocated size from a volume config
// value such as "nvme-vms:vm-101-disk-1,discard=on,size=157184M". Anything that
// claims no guest-disk space (CD-ROMs, cloud-init, host paths, volumes with no
// recorded size) yields zero.
func parseDisk(value string) (storage string, size int64, err error) {
	var volume, rawSize string
	for i, part := range strings.Split(value, ",") {
		k, v, isOption := strings.Cut(part, "=")
		switch {
		case i == 0 && !isOption:
			volume = part
		case k == "file" || k == "volume":
			volume = v
		case k == "media" && v == "cdrom":
			return "", 0, nil
		case k == "size":
			rawSize = v
		}
	}
	storage, _, ok := strings.Cut(volume, ":")
	if !ok || strings.HasPrefix(volume, "/") || rawSize == "" {
		return "", 0, nil
	}
	size, err = parseSize(rawSize)
	return storage, size, err
}

// parseSize parses a Proxmox size: a number with an optional K/M/G/T suffix
// (powers of 1024), or plain bytes.
func parseSize(s string) (int64, error) {
	mult, num := int64(1), s
	if i := strings.IndexByte("KMGT", s[len(s)-1]); i >= 0 {
		mult, num = int64(1)<<(10*(i+1)), s[:len(s)-1]
	}
	n, err := strconv.ParseFloat(num, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("invalid disk size %q", s)
	}
	return int64(n * float64(mult)), nil
}
