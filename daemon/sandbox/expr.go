package sandbox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"go.yaml.in/yaml/v4"
)

// Expression is a computed string in sandbox.yaml: the image reference, or a
// build argument's value. A plain YAML scalar is a constant; a mapping with a
// single $-operator computes. Three operators and nothing more — $const,
// $concat and $hashFiles — because the values these expressions exist for are
// image references whose tags are a hash of tracked files, and a project that
// needs more than concatenation and hashing to name an image has a problem no
// preparation-time expression language should be solving.
//
// Evaluation is a pure function of the checkout: no environment, no clock, no
// network. That is what makes it safe to run on the host before the VM
// exists — the project gains no capability it does not already have by
// hardcoding the result.
type Expression struct {
	node exprNode
}

// exprDepthLimit bounds nesting. Deeper than this is not a value anybody
// wrote by hand; it is an input crafted to be one.
const exprDepthLimit = 10

// IsZero reports an absent expression: the YAML key was not written.
func (e *Expression) IsZero() bool {
	return e.node == nil
}

// UnmarshalYAML decodes a scalar into a constant and a single-$-key mapping
// into its operator. Anything else is refused in terms of what was written.
func (e *Expression) UnmarshalYAML(value *yaml.Node) error {
	node, err := decodeExpr(value, 0)
	if err != nil {
		return err
	}
	e.node = node
	return nil
}

// MarshalYAML preserves the expression's decoded semantics, including when an
// Expression is an unaddressable build-argument map value. Constants have one
// canonical scalar form; the two computed operators retain every operand.
func (e Expression) MarshalYAML() (any, error) {
	switch node := e.node.(type) {
	case nil:
		return nil, nil
	case constExpr:
		return string(node), nil
	case concatExpr:
		parts := make([]Expression, len(node))
		for i, part := range node {
			parts[i] = Expression{node: part}
		}
		return map[string][]Expression{"$concat": parts}, nil
	case hashFilesExpr:
		return map[string]hashFilesExpr{"$hashFiles": node}, nil
	default:
		// A future parser node must gain a lossless encoding before it can hash.
		return nil, fmt.Errorf("cannot encode expression node %T", node)
	}
}

// Validate reports the first rule the expression breaks without touching a
// checkout — operator shapes, path rules, bounds — so the operator reads it
// beside every other config error rather than at preparation.
func (e *Expression) Validate() error {
	if e.node == nil {
		return errors.New("the expression is empty")
	}
	return e.node.validate()
}

// Const is the constant's value when the whole expression is one, and "" when
// it computes. Its callers are validation rules that can only be checked
// early on a value known early — everything else waits for Evaluate.
func (e *Expression) Const() string {
	if c, ok := e.node.(constExpr); ok {
		return string(c)
	}
	return ""
}

// Evaluate computes the string over the checkout at dir. The only reads are
// $hashFiles' file contents; refuse is asked about every file a $hashFiles
// resolves, so the caller can keep the files it withholds from the build
// context — a secrets source, an env file — out of a value that lands in an
// image's history. A nil refuse accepts every tracked file.
func (e *Expression) Evaluate(ctx context.Context, dir string, refuse func(rel string) error) (string, error) {
	if e.node == nil {
		return "", errors.New("the expression is empty")
	}
	return e.node.evaluate(ctx, evalEnv{dir: dir, refuse: refuse})
}

type evalEnv struct {
	dir    string
	refuse func(rel string) error
}

type exprNode interface {
	validate() error
	evaluate(ctx context.Context, env evalEnv) (string, error)
}

type constExpr string

func (c constExpr) validate() error { return nil }

func (c constExpr) evaluate(context.Context, evalEnv) (string, error) { return string(c), nil }

type concatExpr []exprNode

func (c concatExpr) validate() error {
	if len(c) == 0 {
		return errors.New("$concat: the list is empty")
	}
	for i, item := range c {
		if err := item.validate(); err != nil {
			return fmt.Errorf("$concat[%d]: %w", i, err)
		}
	}
	return nil
}

func (c concatExpr) evaluate(ctx context.Context, env evalEnv) (string, error) {
	var out strings.Builder
	for i, item := range c {
		part, err := item.evaluate(ctx, env)
		if err != nil {
			return "", fmt.Errorf("$concat[%d]: %w", i, err)
		}
		out.WriteString(part)
	}
	return out.String(), nil
}

// hashFilesExpr is the first `length` hex characters of the SHA-256 over the
// matched files' contents, concatenated in byte-sorted path order. Deliberately
// the simplest recipe, and one a CI job reproduces byte for byte with
//
//	git ls-files <patterns> | LC_ALL=C sort | xargs cat | sha256sum
//
// (byte for byte for ordinary filenames — a name with spaces or non-ASCII
// needs -z plumbing on the CI side, though the hash here stays deterministic
// either way). It is not GitHub Actions' hashFiles(), which chains per-file
// digests. The
// files are the checkout's *tracked* files — `git ls-files` — because tracked
// is what the project's CI hashed when it published the image this value goes
// looking for, and because it keeps every gitignored, operator-provisioned
// file out of the digest by construction.
type hashFilesExpr struct {
	Files  []string `yaml:"files"`
	Length int      `yaml:"length"`
}

// hashLengthFull is a SHA-256 in hex, the default and the maximum.
const hashLengthFull = sha256.Size * 2

func (h hashFilesExpr) validate() error {
	if len(h.Files) == 0 {
		return errors.New("$hashFiles: no files")
	}
	for i, pattern := range h.Files {
		// The wildcard characters are stripped before the path rules run:
		// `flakes/**` is a fine pattern whose literal segments still must not
		// leave the checkout.
		literal := strings.Map(func(r rune) rune {
			if r == '*' || r == '?' || r == '[' || r == ']' {
				return 'x'
			}
			return r
		}, pattern)
		if err := checkRelPath(literal); err != nil {
			return fmt.Errorf("$hashFiles.files[%d]: %w", i, err)
		}
	}
	if h.Length != 0 && (h.Length < 1 || h.Length > hashLengthFull) {
		return fmt.Errorf("$hashFiles.length: %d is outside 1–%d", h.Length, hashLengthFull)
	}
	return nil
}

func (h hashFilesExpr) evaluate(ctx context.Context, env evalEnv) (string, error) {
	matched, err := trackedFiles(ctx, env.dir, h.Files)
	if err != nil {
		return "", fmt.Errorf("$hashFiles: %w", err)
	}
	if len(matched) == 0 {
		// An empty set would hash to a stable value of nothing, and the
		// expression would quietly compute a reference no CI job ever built.
		return "", fmt.Errorf("$hashFiles: no tracked files match %s", strings.Join(h.Files, ", "))
	}
	digest := sha256.New()
	for _, rel := range matched {
		if env.refuse != nil {
			if err := env.refuse(rel); err != nil {
				return "", fmt.Errorf("$hashFiles: %s: %w", rel, err)
			}
		}
		file, err := os.Open(filepath.Join(env.dir, filepath.FromSlash(rel)))
		if err != nil {
			return "", fmt.Errorf("$hashFiles: read %s: %w", rel, err)
		}
		_, err = io.Copy(digest, file)
		_ = file.Close()
		if err != nil {
			return "", fmt.Errorf("$hashFiles: read %s: %w", rel, err)
		}
	}
	full := hex.EncodeToString(digest.Sum(nil))
	if h.Length == 0 {
		return full, nil
	}
	// The bound validate holds; held here too, because Evaluate on a decoded
	// but unvalidated expression must fail rather than slice out of range.
	if h.Length < 0 || h.Length > hashLengthFull {
		return "", fmt.Errorf("$hashFiles.length: %d is outside 1–%d", h.Length, hashLengthFull)
	}
	return full[:h.Length], nil
}

// trackedFiles is `git ls-files` over the patterns, byte-sorted — C collation,
// the order the recipe promises. Git's pathspec matching is the point, not a
// convenience: it is what the project's CI used to compute the same hash, and
// two matchers for one recipe is one recipe somebody will change in one place.
// Symlinks are filtered out: git lists them, but a hash that read through one
// would be a hash of something outside the tree it claims to describe.
func trackedFiles(ctx context.Context, dir string, patterns []string) ([]string, error) {
	args := append([]string{"-C", dir, "ls-files", "-z", "--"}, patterns...)
	var out, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git ls-files: %w\n%s", err, strings.TrimSpace(stderr.String()))
	}
	var files []string
	for _, rel := range strings.Split(out.String(), "\x00") {
		if rel == "" {
			continue
		}
		info, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil {
			return nil, fmt.Errorf("stat %s: %w", rel, err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		files = append(files, rel)
	}
	sort.Strings(files)
	return files, nil
}

// decodeExpr turns one YAML node into an expression node.
func decodeExpr(value *yaml.Node, depth int) (exprNode, error) {
	if depth > exprDepthLimit {
		return nil, fmt.Errorf("the expression nests deeper than %d levels", exprDepthLimit)
	}
	switch value.Kind {
	case yaml.AliasNode:
		// Refused rather than followed: the one container operator makes an
		// alias cycle expressible, and a value worth anchoring is a value
		// worth writing out.
		return nil, errors.New("a YAML alias is not an expression — write the value out")
	case yaml.ScalarNode:
		if value.ShortTag() == "!!null" {
			return nil, errors.New("null is not an expression — write a string, or remove the key")
		}
		var s string
		if err := value.Decode(&s); err != nil {
			return nil, fmt.Errorf("not a string: %w", err)
		}
		return constExpr(s), nil
	case yaml.MappingNode:
		if len(value.Content) != 2 {
			return nil, errors.New("an expression mapping has exactly one $-operator key")
		}
		key, operand := value.Content[0], value.Content[1]
		switch key.Value {
		case "$const":
			if operand.Kind != yaml.ScalarNode {
				return nil, errors.New("$const: not a string")
			}
			var s string
			if err := operand.Decode(&s); err != nil {
				return nil, fmt.Errorf("$const: not a string: %w", err)
			}
			return constExpr(s), nil
		case "$concat":
			if operand.Kind != yaml.SequenceNode {
				return nil, errors.New("$concat: not a list")
			}
			parts := make(concatExpr, 0, len(operand.Content))
			for i, item := range operand.Content {
				part, err := decodeExpr(item, depth+1)
				if err != nil {
					return nil, fmt.Errorf("$concat[%d]: %w", i, err)
				}
				parts = append(parts, part)
			}
			return parts, nil
		case "$hashFiles":
			var h hashFilesExpr
			if err := decodeKnown(operand, &h); err != nil {
				return nil, fmt.Errorf("$hashFiles: %w", err)
			}
			return h, nil
		default:
			return nil, fmt.Errorf("%q is not an expression operator ($const, $concat, $hashFiles)", key.Value)
		}
	default:
		return nil, errors.New("an expression is a string or a single $-operator mapping")
	}
}

// decodeKnown decodes one YAML node into target, refusing unknown keys —
// yaml.Node.Decode cannot be asked for KnownFields, so the node makes a
// round trip through the encoder into the package's one strict decoder.
func decodeKnown(node *yaml.Node, target any) error {
	raw, err := yaml.Marshal(node)
	if err != nil {
		return fmt.Errorf("re-encode: %w", err)
	}
	return decodeStrict(raw, target)
}
