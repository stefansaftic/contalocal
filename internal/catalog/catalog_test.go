package catalog

import (
	"strings"
	"testing"
)

// applianceSuffixes are images that ship a control panel or GPU stack on top of
// the base OS. There is no matching public container image for them, so the
// docker runtime intentionally refuses them with a clear error.
var applianceSuffixes = []string{"-cpanel", "-plesk", "-cuda"}

func isAppliance(name string) bool {
	for _, s := range applianceSuffixes {
		if strings.Contains(name, s) {
			return true
		}
	}
	return false
}

// TestPlainLinuxImagesAreMapped guards the catalog mapping: every standard
// Linux image that is a plain OS must have a container image, otherwise
// creating an instance from it fails at runtime.
func TestPlainLinuxImagesAreMapped(t *testing.T) {
	for _, img := range StandardImages {
		if img.OSType != "Linux" || isAppliance(img.Name) {
			continue
		}
		if img.DockerImage == "" {
			t.Errorf("%s (%s) is a plain Linux image without a DockerImage mapping", img.Name, img.ID)
		}
	}
}

// TestWindowsImagesAreNotMapped keeps Windows entries honest: they cannot run
// on the docker runtime, so they must not claim a container image.
func TestWindowsImagesAreNotMapped(t *testing.T) {
	for _, img := range StandardImages {
		if img.OSType == "Windows" && img.DockerImage != "" {
			t.Errorf("%s is a Windows image but maps to %q", img.Name, img.DockerImage)
		}
	}
}

// TestDefaultImageIsMapped ensures the image used when a request omits the
// image id can actually run.
func TestDefaultImageIsMapped(t *testing.T) {
	img, ok := FindImage(DefaultImageID)
	if !ok {
		t.Fatalf("default image %s not in catalog", DefaultImageID)
	}
	if img.DockerImage == "" {
		t.Fatalf("default image %s is not mapped", img.Name)
	}
}

// TestImageIDsAreUnique catches copy/paste mistakes in the captured catalog.
func TestImageIDsAreUnique(t *testing.T) {
	seen := map[string]string{}
	for _, img := range StandardImages {
		if prev, dup := seen[img.ID]; dup {
			t.Errorf("image id %s used by %s and %s", img.ID, prev, img.Name)
		}
		seen[img.ID] = img.Name
	}
}
