package usb

import "strings"

// A release has the files of its image apart, so that a server only
// downloads what its stick lacks: the description, and each file under a
// name with its checksum, which is the same in every release that has it.

// ReleaseImage names the file that describes a release's image for an
// architecture, with or without firmware for unusual hardware.
func ReleaseImage(arch string, firmware bool) string {
	if firmware {
		return releasePrefix(arch) + "firmware.json"
	}
	return strings.TrimSuffix(releasePrefix(arch), "-") + ".json"
}

func releasePrefix(arch string) string { return "racksail-usb-" + arch + "-" }

// ReleaseFile names a file of an image, as Lacks lists them, among those of
// a release.
func ReleaseFile(arch string, f File) string {
	if layerNamePattern.MatchString(f.Name) {
		return releasePrefix(arch) + f.Name
	}
	return releasePrefix(arch) + f.Name + "-" + f.SHA256[:12]
}

// Files lists all the files of an image, by the names PutImage looks for
// them under.
func (i Image) Files() []File { return OnStick{}.Lacks(i) }
