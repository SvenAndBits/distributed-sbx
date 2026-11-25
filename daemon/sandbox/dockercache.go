package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/compose-spec/compose-go/v2/dotenv"
	"github.com/compose-spec/compose-go/v2/loader"
	"github.com/compose-spec/compose-go/v2/types"
)

func (c DockerCache) validate() error {
	for i, ref := range c.Images {
		if err := checkImageRef(ref); err != nil {
			return fmt.Errorf("docker.cache.images[%d]: %w", i, err)
		}
	}
	for i, entry := range c.Compose {
		// Caller validation: every entry must name at least one checkout file.
		if len(entry.File) == 0 {
			return fmt.Errorf("docker.cache.compose[%d].file: at least one path is required", i)
		}
		for j, file := range entry.File {
			if err := checkRelPath(file); err != nil {
				return fmt.Errorf("docker.cache.compose[%d].file[%d]: %w", i, j, err)
			}
		}
	}
	for i, pattern := range c.Exclude {
		if _, err := regexp.Compile(pattern); err != nil {
			return fmt.Errorf("docker.cache.exclude[%d]: %w", i, err)
		}
	}
	return nil
}

// ResolveCacheRefs evaluates declared Compose inputs using only checkout .env
// files, never the node's environment. The result is the sorted image set used
// to determine golden disk staleness. No Docker daemon or network is involved.
func ResolveCacheRefs(ctx context.Context, checkoutDir string, cfg *Config) ([]string, error) {
	cache := cfg.Docker.Cache
	if err := cache.validate(); err != nil {
		return nil, err
	}
	refs := slices.Clone(cache.Images)
	for i, entry := range cache.Compose {
		project, err := resolveCacheCompose(ctx, checkoutDir, entry)
		if err != nil {
			return nil, fmt.Errorf("docker.cache.compose[%d]: %w", i, err)
		}
		for _, service := range project.Services {
			// Build-only services declare no image to pull.
			if service.Image != "" {
				if err := checkImageRef(service.Image); err != nil {
					return nil, fmt.Errorf("docker.cache.compose[%d] service %s image: %w", i, service.Name, err)
				}
				refs = append(refs, service.Image)
			}
		}
	}
	for _, pattern := range cache.Exclude {
		exclude, err := regexp.Compile(pattern)
		if err != nil {
			return nil, fmt.Errorf("docker.cache.exclude: %w", err)
		}
		refs = slices.DeleteFunc(refs, exclude.MatchString)
	}
	slices.Sort(refs)
	return slices.Compact(refs), nil
}

func resolveCacheCompose(ctx context.Context, checkout string, entry CacheCompose) (*types.Project, error) {
	root, err := filepath.EvalSymlinks(checkout)
	if err != nil {
		return nil, fmt.Errorf("resolve checkout %s: %w", checkout, err)
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve checkout %s: %w", checkout, err)
	}
	files := make([]string, 0, len(entry.File))
	for _, file := range entry.File {
		file = filepath.Join(root, file)
		if err := cachePath(root, file, false); err != nil {
			return nil, err
		}
		files = append(files, file)
	}
	working := filepath.Dir(files[0])
	env, err := cacheEnvironment(root, working, nil, nil)
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		if err := checkCacheComposePaths(ctx, root, file, working, working, env, nil); err != nil {
			return nil, err
		}
	}
	project, err := loader.LoadWithContext(ctx, types.ConfigDetails{
		WorkingDir: working, ConfigFiles: types.ToConfigFiles(files), Environment: env,
	}, func(opts *loader.Options) {
		opts.SetProjectName("distributed-cache", true)
		opts.Profiles = entry.Profiles
		opts.SelectedServices = entry.Services
		// Only images are consumed. Do not read runtime env_file or label_file.
		opts.SkipResolveEnvironment = true
		opts.SkipResolveLabels = true
	})
	if err != nil {
		return nil, fmt.Errorf("load Compose %s: %w", files[0], err)
	}
	return project, nil
}

// cachePath checks every file before Compose can read it, including symlinks.
// Remote resources are refused rather than installing git or OCI loaders.
func cachePath(root, file string, optional bool) error {
	absolute, err := filepath.Abs(file)
	if err != nil {
		return fmt.Errorf("resolve cache path %s: %w", file, err)
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	// Optional env files may be absent, but their existing ancestors and any
	// dangling symlink must still resolve inside the checkout.
	candidate := absolute
	for optional && errors.Is(err, os.ErrNotExist) {
		info, statErr := os.Lstat(candidate)
		if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
			return fmt.Errorf("resolve cache path %s: %w", file, statErr)
		}
		if statErr == nil && info.Mode()&os.ModeSymlink != 0 {
			target, linkErr := os.Readlink(candidate)
			if linkErr != nil {
				return fmt.Errorf("resolve cache path %s: %w", file, linkErr)
			}
			candidate = cacheAbsolute(filepath.Dir(candidate), target)
		} else {
			candidate = filepath.Dir(candidate)
		}
		resolved, err = filepath.EvalSymlinks(candidate)
	}
	if err != nil {
		return fmt.Errorf("resolve cache path %s: %w", file, err)
	}
	rel, err := filepath.Rel(root, resolved)
	if err != nil {
		return fmt.Errorf("resolve cache path %s: %w", file, err)
	}
	// Checkout containment protects the node's files from project declarations.
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("cache path %s resolves outside checkout %s", file, root)
	}
	return nil
}

func cacheEnvironment(root, working string, files []string, inherited types.Mapping) (types.Mapping, error) {
	if len(files) == 0 {
		file := filepath.Join(working, ".env")
		if err := cachePath(root, file, true); err != nil {
			return nil, err
		}
		if _, err := os.Stat(file); errors.Is(err, os.ErrNotExist) {
			return inherited.Clone(), nil // A checkout need not provide .env.
		}
		files = []string{file}
	}
	for _, file := range files {
		if err := cachePath(root, file, false); err != nil {
			return nil, err
		}
	}
	env, err := dotenv.GetEnvFromFile(inherited, files)
	if err != nil {
		return nil, fmt.Errorf("read Compose environment %s: %w", files, err)
	}
	return inherited.Clone().Merge(env), nil
}

// checkCacheComposePaths uses compose-go's interpolated canonical model before
// enabling includes or extends. This preflight is necessary because its resource
// loaders do not intercept include env files. Compose still owns all evaluation.
func checkCacheComposePaths(ctx context.Context, root, file, working, includeWorking string, env types.Mapping, ancestors []string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("resolve Compose %s: %w", file, err)
	}
	if err := cachePath(root, file, false); err != nil {
		return err
	}
	// Compose validates service and include cycles itself. Stop preflight at a
	// source already checked in this directory; same-file extends can be valid.
	source := file + "\x00" + working
	if slices.Contains(ancestors, source) {
		return nil
	}
	ancestors = append(slices.Clone(ancestors), source)
	model, err := loader.LoadModelWithContext(ctx, types.ConfigDetails{
		WorkingDir: working, ConfigFiles: types.ToConfigFiles([]string{file}), Environment: env,
	}, func(opts *loader.Options) {
		opts.SetProjectName("distributed-cache", true)
		opts.SkipInclude = true
		opts.SkipExtends = true
		opts.SkipValidation = true
		opts.SkipDefaultValues = true
		opts.ResolvePaths = false
	})
	if err != nil {
		return fmt.Errorf("load Compose paths %s: %w", file, err)
	}
	var paths struct {
		Include  []types.IncludeConfig `yaml:"include"`
		Services map[string]struct {
			Extends  *types.ExtendsConfig `yaml:"extends"`
			EnvFiles []types.EnvFile      `yaml:"env_file"`
		} `yaml:"services"`
	}
	if err := loader.Transform(model, &paths); err != nil {
		return fmt.Errorf("decode Compose paths %s: %w", file, err)
	}
	for _, service := range paths.Services {
		for _, f := range service.EnvFiles {
			if err := cachePath(root, cacheAbsolute(working, f.Path), !bool(f.Required)); err != nil {
				return err
			}
		}
		if service.Extends != nil && service.Extends.File != "" {
			extended := cacheAbsolute(working, service.Extends.File)
			if err := checkCacheComposePaths(ctx, root, extended, filepath.Dir(extended), filepath.Dir(extended), env, ancestors); err != nil {
				return err
			}
		}
	}
	for _, include := range paths.Include {
		// Caller validation: an include must name a file before its directory is used.
		if len(include.Path) == 0 {
			return fmt.Errorf("Compose include in %s requires a path", file)
		}
		dir := filepath.Dir(cacheAbsolute(working, include.Path[0]))
		if include.ProjectDirectory != "" {
			dir = cacheAbsolute(includeWorking, include.ProjectDirectory)
		}
		if err := cachePath(root, dir, false); err != nil {
			return err
		}
		envFiles := make([]string, 0, len(include.EnvFile))
		for _, f := range include.EnvFile {
			// Compose resolves explicit include env files from ConfigDetails.WorkingDir,
			// which can be relative for an included model. Check the path it reads,
			// not a separately inferred path in the included file's directory.
			envFiles = append(envFiles, cacheAbsolute(includeWorking, f))
		}
		includedEnv, err := cacheEnvironment(root, dir, envFiles, env)
		if err != nil {
			return err
		}
		for _, f := range include.Path {
			nextWorking := dir
			if !filepath.IsAbs(include.ProjectDirectory) {
				nextWorking, err = filepath.Rel(working, dir)
				if err != nil {
					return fmt.Errorf("resolve include directory %s: %w", dir, err)
				}
			}
			if err := checkCacheComposePaths(ctx, root, cacheAbsolute(working, f), dir, nextWorking, includedEnv, ancestors); err != nil {
				return err
			}
		}
	}
	return nil
}

func cacheAbsolute(dir, file string) string {
	if filepath.IsAbs(file) {
		return file
	}
	return filepath.Join(dir, file)
}
