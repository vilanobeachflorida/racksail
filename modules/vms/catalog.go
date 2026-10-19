package vms

// BuiltinTemplate is a template Racksail comes with: a starting point the
// wizard offers beside the templates people saved.
type BuiltinTemplate struct {
	// ID tells the built-in templates apart.
	ID       string       `json:"id" doc:"What tells the template apart" example:"debian-13"`
	Template TemplateSpec `json:"template" doc:"The template"`
	// Needs says what the template needs before machines can be made from
	// it, such as installation media in the ISO library.
	Needs []string `json:"needs,omitempty" doc:"What the template needs first: windows-media for Windows installation media in the ISO library, virtio-drivers for the virtio drivers' ISO image"`
	// Popular templates are shown first.
	Popular bool `json:"popular,omitempty" doc:"Whether the wizard shows it first"`
}

// The virtio drivers for Windows, from the Fedora project, which the ISO
// library downloads when someone adds them; the checksum comes from
// whoever adds them, since the project publishes none beside the image.
const (
	VirtioDriversURL  = "https://fedorapeople.org/groups/virt/virtio-win/direct-downloads/stable-virtio/virtio-win.iso"
	VirtioDriversName = "virtio-win.iso"
)

// builtinTemplates are the templates Racksail comes with: cloud images of
// the common distributions, which run cloud-init on first boot, the same
// as system containers, and Windows, which installs from media in the
// library with the virtio drivers put into it.
var builtinTemplates = []BuiltinTemplate{
	{ID: "debian-13", Popular: true, Template: TemplateSpec{
		Name: "Debian 13", Description: "Debian 13 (trixie) from its cloud image, set up by cloud-init on first boot.",
		Type: TypeVM, OS: "linux", Image: "debian/13/cloud", CPUs: 2, MemoryMB: 2048, DiskGB: 20, Network: "nat",
		Firmware: Firmware{Type: "uefi", SecureBoot: true}, CloudInit: &CloudInit{},
	}},
	{ID: "ubuntu-24.04", Popular: true, Template: TemplateSpec{
		Name: "Ubuntu 24.04 LTS", Description: "Ubuntu 24.04 LTS (Noble Numbat) from its cloud image, set up by cloud-init on first boot.",
		Type: TypeVM, OS: "linux", Image: "ubuntu/24.04/cloud", CPUs: 2, MemoryMB: 2048, DiskGB: 20, Network: "nat",
		Firmware: Firmware{Type: "uefi", SecureBoot: true}, CloudInit: &CloudInit{},
	}},
	{ID: "windows-11", Popular: true, Needs: []string{"windows-media", "virtio-drivers"}, Template: TemplateSpec{
		Name: "Windows 11", Description: "Windows 11 from your installation media, with a virtual TPM, Secure Boot and the virtio drivers put into the media so Setup sees the disk and network.",
		Type: TypeVM, OS: "windows", CPUs: 4, MemoryMB: 8192, DiskGB: 64, Network: "nat",
		Firmware: Firmware{Type: "uefi", SecureBoot: true, TPM: true},
	}},
	{ID: "debian-13-container", Popular: true, Template: TemplateSpec{
		Name: "Debian 13 system container", Description: "A Debian 13 system container: a whole system sharing the server's kernel, light and quick to start.",
		Type: TypeContainer, OS: "linux", Image: "debian/13/cloud", CPUs: 1, MemoryMB: 1024, DiskGB: 10, Network: "nat", CloudInit: &CloudInit{},
	}},
	{ID: "debian-12", Template: TemplateSpec{
		Name: "Debian 12", Description: "Debian 12 (bookworm) from its cloud image, set up by cloud-init on first boot.",
		Type: TypeVM, OS: "linux", Image: "debian/12/cloud", CPUs: 2, MemoryMB: 2048, DiskGB: 20, Network: "nat",
		Firmware: Firmware{Type: "uefi", SecureBoot: true}, CloudInit: &CloudInit{},
	}},
	{ID: "ubuntu-26.04", Template: TemplateSpec{
		Name: "Ubuntu 26.04 LTS", Description: "Ubuntu 26.04 LTS from its cloud image, set up by cloud-init on first boot.",
		Type: TypeVM, OS: "linux", Image: "ubuntu/26.04/cloud", CPUs: 2, MemoryMB: 2048, DiskGB: 20, Network: "nat",
		Firmware: Firmware{Type: "uefi", SecureBoot: true}, CloudInit: &CloudInit{},
	}},
	{ID: "almalinux-10", Template: TemplateSpec{
		Name: "AlmaLinux 10", Description: "AlmaLinux 10 from its cloud image, set up by cloud-init on first boot.",
		Type: TypeVM, OS: "linux", Image: "almalinux/10/cloud", CPUs: 2, MemoryMB: 2048, DiskGB: 20, Network: "nat",
		Firmware: Firmware{Type: "uefi"}, CloudInit: &CloudInit{},
	}},
	{ID: "rockylinux-10", Template: TemplateSpec{
		Name: "Rocky Linux 10", Description: "Rocky Linux 10 from its cloud image, set up by cloud-init on first boot.",
		Type: TypeVM, OS: "linux", Image: "rockylinux/10/cloud", CPUs: 2, MemoryMB: 2048, DiskGB: 20, Network: "nat",
		Firmware: Firmware{Type: "uefi"}, CloudInit: &CloudInit{},
	}},
	{ID: "alpine", Template: TemplateSpec{
		Name: "Alpine Linux", Description: "Alpine Linux from its cloud image: small, for services that need little.",
		Type: TypeVM, OS: "linux", Image: "alpine/edge/cloud", CPUs: 1, MemoryMB: 512, DiskGB: 8, Network: "nat",
		Firmware: Firmware{Type: "uefi"}, CloudInit: &CloudInit{},
	}},
	{ID: "windows-server-2025", Needs: []string{"windows-media", "virtio-drivers"}, Template: TemplateSpec{
		Name: "Windows Server 2025", Description: "Windows Server 2025 from your installation media, with a virtual TPM and the virtio drivers put into the media.",
		Type: TypeVM, OS: "windows", CPUs: 4, MemoryMB: 8192, DiskGB: 64, Network: "nat",
		Firmware: Firmware{Type: "uefi", SecureBoot: true, TPM: true},
	}},
	{ID: "iso", Template: TemplateSpec{
		Name: "Install from an ISO image", Description: "An empty virtual machine that boots from an ISO image of the library, to install any operating system.",
		Type: TypeVM, OS: "other", CPUs: 2, MemoryMB: 2048, DiskGB: 32, Network: "nat", Firmware: Firmware{Type: "uefi"},
	}},
	{ID: "ubuntu-24.04-container", Template: TemplateSpec{
		Name: "Ubuntu 24.04 system container", Description: "An Ubuntu 24.04 LTS system container, sharing the server's kernel.",
		Type: TypeContainer, OS: "linux", Image: "ubuntu/24.04/cloud", CPUs: 1, MemoryMB: 1024, DiskGB: 10, Network: "nat", CloudInit: &CloudInit{},
	}},
	{ID: "docker-host-container", Template: TemplateSpec{
		Name: "Container host", Description: "A Debian 13 system container that may run containers of its own, such as Docker.",
		Type: TypeContainer, OS: "linux", Image: "debian/13/cloud", CPUs: 2, MemoryMB: 2048, DiskGB: 20, Network: "nat",
		CloudInit: &CloudInit{Packages: []string{"docker.io"}}, Nesting: true,
	}},
}

// BuiltinTemplates returns the templates Racksail comes with, the popular
// first.
func BuiltinTemplates() []BuiltinTemplate {
	out := make([]BuiltinTemplate, 0, len(builtinTemplates))
	for _, popular := range []bool{true, false} {
		for _, t := range builtinTemplates {
			if t.Popular == popular {
				out = append(out, t)
			}
		}
	}
	return out
}
