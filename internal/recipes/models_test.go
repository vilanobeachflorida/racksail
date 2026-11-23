package recipes

import "testing"

// A model's files are downloaded and checked by the resource its recipe
// creates, so installing it doesn't fetch them first; other items' files
// are checked before anything of them is installed.
func TestModelFilesAreLeftToTheirResource(t *testing.T) {
	d := Download{URL: "https://example.com/model.gguf", SHA256: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", Size: 5 << 30}
	model := &Recipe{Kind: KindModel, Downloads: []Download{d}}
	if got := unverified(model, InstallationStatus{}); len(got) != 0 {
		t.Errorf("a model's files are checked at install: %+v", got)
	}
	app := &Recipe{Kind: KindApp, Downloads: []Download{d}}
	if got := unverified(app, InstallationStatus{}); len(got) != 1 {
		t.Errorf("an app's files = %+v, want the one it pins", got)
	}
	verified := InstallationStatus{Downloads: []VerifiedDownload{{URL: d.URL, SHA256: d.SHA256, Size: d.Size}}}
	if got := unverified(app, verified); len(got) != 0 {
		t.Errorf("an app's checked files are checked again: %+v", got)
	}
}
