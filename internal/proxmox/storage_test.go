package proxmox

import (
	"context"
	"errors"
	"net/http"
	"testing"
)

// Payloads are from pve-api, the node whose 3.3 TiB thin pool was reported as
// its 108 GiB root filesystem.
const (
	localStorage = `{"storage":"local","content":"snippets,import,iso,backup","active":1,"enabled":1,"shared":0,"total":116437233664}`
	nvmeStorage  = `{"storage":"nvme-vms","content":"images","active":1,"enabled":1,"shared":0,"total":3640123195392}`
	cephStorage  = `{"storage":"ceph","content":"images","active":1,"enabled":1,"shared":1,"total":99999999999999}`
	downStorage  = `{"storage":"down","content":"images","active":0,"enabled":1,"shared":0,"total":5000000000}`
)

func serve(t *testing.T, routes map[string]string) *Client {
	t.Helper()
	return newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		body, ok := routes[r.URL.Path]
		if !ok {
			http.Error(w, "nope", http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(body))
	})
}

func TestNodeDisk(t *testing.T) {
	const base = "/api2/json/nodes/pve-api"
	c := serve(t, map[string]string{
		base + "/storage": `{"data":[` + localStorage + "," + nvmeStorage + "," + cephStorage + "," + downStorage + `]}`,
		base + "/qemu/100/config": `{"data":{"cores":4,"name":"fw01",
			"ide2":"local:iso/OPNsense.iso,media=cdrom,size=2052456K",
			"scsi0":"nvme-vms:vm-100-disk-0,iothread=1,size=100G",
			"scsihw":"virtio-scsi-single"}}`,
		base + "/qemu/101/config": `{"data":{
			"efidisk0":"nvme-vms:vm-101-disk-0,efitype=4m,size=4M",
			"ide0":"nvme-vms:vm-101-cloudinit,media=cdrom",
			"ide2":"none,media=cdrom",
			"virtio0":"nvme-vms:vm-101-disk-1,backup=0,size=157184M",
			"virtio1":"ceph:vm-101-disk-2,size=1T"}}`,
		base + "/lxc/102/config": `{"data":{"rootfs":"nvme-vms:subvol,size=8G","mp0":"/mnt/host,mp=/data,size=1T"}}`,
	})

	got, err := c.NodeDisk(context.Background(), "pve-api", []Guest{{"qemu", 100}, {"qemu", 101}, {"lxc", 102}})
	if err != nil {
		t.Fatal(err)
	}
	const mib = int64(1 << 20)
	want := NodeDisk{TotalBytes: 3640123195392, AllocatedBytes: 100*gib + 4*mib + 157184*mib + 8*gib}
	if got != want {
		t.Errorf("NodeDisk = %+v; want %+v", got, want)
	}
}

// Unknown must never be reported as a number: the scheduler would act on it.
func TestNodeDiskErrorsWhenUnknown(t *testing.T) {
	const base = "/api2/json/nodes/n"
	for name, routes := range map[string]map[string]string{
		"storage forbidden": {},
		"guest forbidden":   {base + "/storage": `{"data":[` + nvmeStorage + `]}`},
		"bad size": {
			base + "/storage":         `{"data":[` + nvmeStorage + `]}`,
			base + "/qemu/100/config": `{"data":{"scsi0":"nvme-vms:x,size=lots"}}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := serve(t, routes).NodeDisk(context.Background(), "n", []Guest{{"qemu", 100}}); err == nil {
				t.Fatal("want error")
			}
		})
	}
	for name, list := range map[string]string{"filtered to nothing": "", "shared only": cephStorage, "no images": localStorage} {
		t.Run(name, func(t *testing.T) {
			c := serve(t, map[string]string{base + "/storage": `{"data":[` + list + `]}`})
			if _, err := c.NodeDisk(context.Background(), "n", nil); !errors.Is(err, ErrNoLocalStorage) {
				t.Fatalf("err = %v; want ErrNoLocalStorage", err)
			}
		})
	}
}
