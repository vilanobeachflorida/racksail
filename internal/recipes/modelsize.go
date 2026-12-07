package recipes

// The size classes of assistant models, which a model recipe names in its
// model's size and the model picker and the setup wizard recommend by.
const (
	ModelSmall  = "small"
	ModelMedium = "medium"
	ModelLarge  = "large"
)

// ModelMemoryMB is the most memory a model of each size class needs, in MB.
var ModelMemoryMB = map[string]int64{ModelSmall: 4096, ModelMedium: 8192, ModelLarge: 16384}

// modelClasses are the size classes from the largest, each with the memory
// a server needs for it, in GB: a small model from 4 GB, and a medium or a
// large one from twice what it needs at most, 16 and 32 GB, which leaves
// half for what else the server runs.
var modelClasses = []struct {
	size string
	gb   int64
}{
	{ModelLarge, 32},
	{ModelMedium, 16},
	{ModelSmall, 4},
}

// ModelSizeFor returns the largest size class of model that suits a server
// with this much memory, in bytes, or "" when none does and a provider
// suits better. A server reports less memory than it has, since the
// firmware and the kernel keep some, and more when room is kept for a crash
// dump, so a server counts as having a class's figure from seven eighths of
// it.
func ModelSizeFor(memoryBytes int64) string {
	for _, c := range modelClasses {
		if memoryBytes >= (c.gb<<30)/8*7 {
			return c.size
		}
	}
	return ""
}
