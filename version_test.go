package gofast

import (
	"regexp"
	"testing"
)

func TestFrameworkVersionIsSemantic(t *testing.T) {
	semver := regexp.MustCompile(`^\d+\.\d+\.\d+$`)
	if !semver.MatchString(FrameworkVersion) {
		t.Fatalf("FrameworkVersion=%q não segue MAJOR.MINOR.PATCH", FrameworkVersion)
	}
}

func TestAppUsesFrameworkVersion(t *testing.T) {
	app := New()
	if app.version != FrameworkVersion {
		t.Fatalf("App.version=%q, esperado %q", app.version, FrameworkVersion)
	}
	doc := app.OpenAPI()
	if doc.Info.Version != FrameworkVersion {
		t.Fatalf("OpenAPI Info.Version=%q, esperado %q", doc.Info.Version, FrameworkVersion)
	}
}
