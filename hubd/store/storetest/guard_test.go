package storetest_test

// TestTestsNameNoHubDatabaseFile is a caller-validation guard for the move of
// hubd's store to PostgreSQL: tests reach a hub database only through
// storetest.Database (Go) or createHubDatabase in web/e2e/hubd.ts
// (TypeScript), so the switch changes the helpers and not every test. It
// flags the hub.db file name, storetest.Path, store.Open and
// store.OpenWithClock, and raw SQLite opens (sql.Open("sqlite", node:sqlite).
//
// It covers Go and TypeScript test code in the whole repository: _test.go,
// .test.ts(x) and .spec.ts(x) files, and every file in a test-only directory
// (see testOnly). Production code is out of scope: hubd's command, the
// doctor's database, backup and container code, and packaging name hub.db
// because they manage the real file. hubd/store and hubd/internal/testdb own
// the database and are skipped.
//
// The guard is deleted with the SQLite store (task S22).

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The ways a test reaches a hub database's SQLite file directly.
const (
	hubDBFile     = "hub.db"
	storetestPath = "storetest.Path"
	storeOpen     = "store.Open"
	sqlOpen       = "sql.Open sqlite"
	nodeSQLite    = "node:sqlite"
)

// hubDatabasePatterns maps each way to its pattern. sqlOpen is not checked
// under daemon/: the node holds no hub database, so its SQLite opens are
// OpenCode's.
var hubDatabasePatterns = map[string]*regexp.Regexp{
	hubDBFile:     regexp.MustCompile(`\bhub\.db\b`),
	storetestPath: regexp.MustCompile(`\bstoretest\.Path\b`),
	storeOpen:     regexp.MustCompile(`\bstore\.(Open|OpenWithClock)\(`),
	sqlOpen:       regexp.MustCompile(`\bsql\.Open\("sqlite"`),
	nodeSQLite:    regexp.MustCompile(`["']node:sqlite["']`),
}

// hubDatabaseException lets one test file match the listed patterns.
type hubDatabaseException struct {
	allows []string
	reason string
}

// hubDatabaseExceptions are the test files allowed to match, each with the
// patterns it may match and its reason. An allowed pattern the file no longer
// matches fails the guard, so the list shrinks as the exceptions are
// rewritten.
var hubDatabaseExceptions = map[string]hubDatabaseException{
	"hubd/cmd/distributed-hubd/main_test.go":    {[]string{hubDBFile}, "tests the --db and --data-dir flags, reset of the database file and its journals"},
	"hubd/cmd/distributed-hubd/setup_test.go":   {[]string{hubDBFile}, "tests setup and password with a relative or configured database path"},
	"hubd/cmd/distributed-hubd/hubdek_test.go":  {[]string{hubDBFile}, "tests that the key files land beside the database or in the data directory"},
	"hubd/cmd/distributed-hubd/recover_test.go": {[]string{hubDBFile}, "tests recover with a data directory apart from the database file"},

	"doctor/database_test.go":                      {[]string{hubDBFile, sqlOpen}, "tests the doctor's schema check of the hub's SQLite file"},
	"doctor/backup_test.go":                        {[]string{hubDBFile, sqlOpen}, "tests the doctor's SQLite backup of the hub database"},
	"doctor/cmd/distributed-doctor/backup_test.go": {[]string{hubDBFile, sqlOpen}, "tests the backup-hub-database verb on a SQLite file"},
	"doctor/fix_test.go":                           {[]string{hubDBFile, sqlOpen}, "tests the doctor's database upgrade and its SQLite backup"},
	"doctor/configuration_test.go":                 {[]string{hubDBFile, storeOpen}, "tests the doctor's reads of hub settings from a database file it is given"},
	"doctor/apply_test.go":                         {[]string{hubDBFile}, "carries hub.db as a path in fake machine state"},
	"doctor/brewenv_test.go":                       {[]string{hubDBFile}, "carries hub.db as a path in a fake Homebrew environment"},
	"doctor/containers_docker_test.go":             {[]string{hubDBFile}, "carries hub.db as a path in a container image and its backup"},
	"doctor/containers_test.go":                    {[]string{hubDBFile}, "carries hub.db as a path in fake container commands"},
	"doctor/install_test.go":                       {[]string{hubDBFile}, "carries hub.db as a path in a fake command's output"},
	"doctor/render_test.go":                        {[]string{hubDBFile}, "carries hub.db as a path in rendered output"},
	"doctor/system_test.go":                        {[]string{hubDBFile}, "carries hub.db as a path in fake service environments"},

	"web/e2e-vm/doctor-update.test.ts": {[]string{hubDBFile}, "probes the packaged hub's SQLite file on a guest until the update test is rewritten (S20)"},
}

// skippedDirectories own the hub database: the store, its test helpers and
// the template copier.
var skippedDirectories = []string{"hubd/store", "hubd/internal/testdb"}

func TestTestsNameNoHubDatabaseFile(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("the repository root %s has no go.mod: %v", root, err)
	}
	matched := map[string]map[string]bool{}
	scanned := 0
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := filepath.ToSlash(strings.TrimPrefix(path, root+string(filepath.Separator)))
		if entry.IsDir() {
			name := entry.Name()
			if path != root && (strings.HasPrefix(name, ".") || name == "node_modules" || slices.Contains(skippedDirectories, rel)) {
				return filepath.SkipDir
			}
			return nil
		}
		if !testCode(rel) {
			return nil
		}
		scanned++
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for name, pattern := range hubDatabasePatterns {
			if name == sqlOpen && strings.HasPrefix(rel, "daemon/") {
				continue
			}
			location := pattern.FindIndex(content)
			if location == nil {
				continue
			}
			if matched[rel] == nil {
				matched[rel] = map[string]bool{}
			}
			matched[rel][name] = true
			if !slices.Contains(hubDatabaseExceptions[rel].allows, name) {
				line := 1 + strings.Count(string(content[:location[0]]), "\n")
				t.Errorf("%s:%d names %q: open hub databases through storetest.Database or createHubDatabase", rel, line, content[location[0]:location[1]])
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if scanned == 0 {
		t.Fatal("the guard found no test files to scan")
	}
	for rel, exception := range hubDatabaseExceptions {
		for _, name := range exception.allows {
			if !matched[rel][name] {
				t.Errorf("%s is allowed to match %s but no longer does; remove it from hubDatabaseExceptions", rel, name)
			}
		}
	}
}

// testCode reports whether rel is a Go or TypeScript file of test code: a
// test file, or any file in a directory only tests use.
func testCode(rel string) bool {
	switch {
	case strings.HasSuffix(rel, "_test.go"):
		return true
	case strings.HasSuffix(rel, ".go"), strings.HasSuffix(rel, ".ts"), strings.HasSuffix(rel, ".tsx"), strings.HasSuffix(rel, ".mts"):
	default:
		return false
	}
	for _, suffix := range []string{".test.ts", ".test.tsx", ".spec.ts", ".spec.tsx"} {
		if strings.HasSuffix(rel, suffix) {
			return true
		}
	}
	return testOnly(rel)
}

// testOnly reports whether a directory of rel holds only test code: the
// repository's internal/ test helpers, end-to-end suites, fixtures, testdata,
// web/testing and web/mock, and packages named like storetest.
func testOnly(rel string) bool {
	segments := strings.Split(rel, "/")
	if segments[0] == "internal" {
		return true
	}
	for _, segment := range segments[:len(segments)-1] {
		switch {
		case strings.HasPrefix(segment, "e2e"), segment == "testdata", segment == "fixtures", segment == "testing", segment == "mock", strings.HasSuffix(segment, "test"):
			return true
		}
	}
	return false
}
