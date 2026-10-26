package system

import (
	"cmp"
	"slices"
)

// BtrfsCopies is how many copies of each block a Btrfs profile keeps: dup
// keeps two on one device, raid1 and raid10 two on different devices, and
// raid1c3 and raid1c4 three and four.
func BtrfsCopies(profile string) int {
	switch profile {
	case "dup", "raid1", "raid10":
		return 2
	case "raid1c3":
		return 3
	case "raid1c4":
		return 4
	}
	return 1
}

// BtrfsMinDevices is the fewest devices the kernel keeps a profile on;
// btrfs refuses to take a device out of a filesystem below it.
func BtrfsMinDevices(profile string) int {
	switch profile {
	case "raid1", "raid10", "raid5":
		return 2
	case "raid1c3", "raid6":
		return 3
	case "raid1c4":
		return 4
	}
	return 1
}

// BtrfsTolerance is how many devices a profile's chunks can lose and keep
// their data. dup keeps both its copies on the same device, so it loses
// none.
func BtrfsTolerance(profile string) int {
	switch profile {
	case "raid1", "raid10", "raid5":
		return 1
	case "raid1c3", "raid6":
		return 2
	case "raid1c4":
		return 3
	}
	return 0
}

// BtrfsUsable is how much data devices of the given sizes hold in a
// profile. Every block is kept as many times as the profile says, each
// copy on a different device but for dup's, so a device larger than the
// others together can't be filled.
func BtrfsUsable(sizes []int64, profile string) int64 {
	var total int64
	for _, s := range sizes {
		total += max(s, 0)
	}
	sorted := slices.Clone(sizes)
	slices.SortFunc(sorted, func(a, b int64) int { return cmp.Compare(b, a) })
	// Parity profiles give up about a device's worth for each parity.
	if parity := map[string]int{"raid5": 1, "raid6": 2}[profile]; parity > 0 {
		if len(sorted) <= parity {
			return 0
		}
		return max(0, total-int64(parity)*sorted[0])
	}
	copies := BtrfsCopies(profile)
	if profile == "dup" || copies <= 1 {
		return total / int64(copies)
	}
	if len(sizes) < copies {
		return 0
	}
	// With the j largest devices full, what the others hold bounds the
	// rest: the least of those bounds is what fits.
	usable, rest := total/int64(copies), total
	for j := 0; j < copies-1; j++ {
		rest -= sorted[j]
		usable = min(usable, rest/int64(copies-j-1))
	}
	return usable
}
