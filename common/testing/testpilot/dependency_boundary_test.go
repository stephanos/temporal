package testpilot

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const serverModule = "go.temporal.io/server/"

// forbiddenPrefixes are what no Testpilot package imports: repository tests and Umpire tooling,
// which import Testpilot.
var forbiddenPrefixes = []string{serverModule + "tests", serverModule + "tools/umpire"}

type testpilotPackage struct {
	Dir          string
	GoFiles      []string
	ImportPath   string
	Imports      []string
	TestImports  []string
	XTestImports []string
}

// boundaryProblems names each import that crosses the Testpilot boundary.
func boundaryProblems(packages []testpilotPackage) []string {
	var problems []string
	for _, pkg := range packages {
		check := func(imported string) {
			for _, prefix := range forbiddenPrefixes {
				if imported == prefix || strings.HasPrefix(imported, prefix+"/") {
					problems = append(problems, pkg.ImportPath+" imports "+imported)
				}
			}
			if strings.HasPrefix(imported, "umpire.local/") || strings.HasPrefix(imported, "github.com/temporalio/umpire/") {
				problems = append(problems, pkg.ImportPath+" imports the Model host "+imported)
			}
		}
		for _, imported := range pkg.Imports {
			check(imported)
		}
		for _, imported := range append(slices.Clone(pkg.TestImports), pkg.XTestImports...) {
			check(imported)
		}
	}
	slices.Sort(problems)
	return problems
}

// No Testpilot package imports the Model's packages or what imports Testpilot.
func TestTestpilotDependencyBoundary(t *testing.T) {
	root, err := filepath.Abs("../../..")
	require.NoError(t, err)
	command := exec.Command("go", "list", "-tags", "test_dep", "-json", "./common/testing/testpilot/...")
	command.Dir = root
	output, err := command.Output()
	require.NoError(t, err)
	var packages []testpilotPackage
	var paths []string
	decoder := json.NewDecoder(bytes.NewReader(output))
	for {
		var pkg testpilotPackage
		err := decoder.Decode(&pkg)
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		packages, paths = append(packages, pkg), append(paths, pkg.ImportPath)
	}
	require.Contains(t, paths, serverModule+"common/testing/testpilot/temporal/provision")
	require.Empty(t, boundaryProblems(packages))
}

func TestTestpilotDependencyBoundaryRejectsForbiddenEdges(t *testing.T) {
	other := serverModule + "common/testing/testpilot/temporal/provision"
	for name, test := range map[string]struct {
		pkg  testpilotPackage
		want string
	}{
		"a package imports repository tests": {testpilotPackage{ImportPath: other, Imports: []string{serverModule + "tests/testcore"}},
			other + " imports " + serverModule + "tests/testcore"},
		"a test imports Umpire tooling": {testpilotPackage{ImportPath: other, TestImports: []string{serverModule + "tools/umpire/ir"}},
			other + " imports " + serverModule + "tools/umpire/ir"},
		"another package imports the Runner": {testpilotPackage{ImportPath: other, Imports: []string{"github.com/temporalio/umpire/hosts/go/runner"}},
			other + " imports the Model host github.com/temporalio/umpire/hosts/go/runner"},
		"a test imports a Model host": {testpilotPackage{ImportPath: other, XTestImports: []string{"umpire.local/temporal"}},
			other + " imports the Model host umpire.local/temporal"},
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, []string{test.want}, boundaryProblems([]testpilotPackage{test.pkg}))
		})
	}
}
