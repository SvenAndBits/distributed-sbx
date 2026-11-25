# Downloading a release asset from a private repository.
#
# Homebrew fetches with curl and no credentials, which gets a 404 from a private
# repository's release assets — and gets it twice, because it resolves the URL
# with a HEAD request before it downloads. So `fetch` is replaced wholesale
# rather than `_fetch` overridden: there is nothing worth keeping from a method
# whose first act is a request that cannot succeed.
#
# `gh` does the download instead, which means the credentials are the ones the
# operator already has from `gh auth login`. Nothing here reads, stores or asks
# for a token.
#
# This file exists only because github.com/SvenAndBits/distributed-sbx is private. When it
# is not, delete this and put a plain `url` in each formula: everything below is
# a workaround for one fact.
require "download_strategy"

class GitHubCliDownloadStrategy < CurlDownloadStrategy
  RELEASE_ASSET = %r{
    \Ahttps://github\.com/
    (?<repo>[^/]+/[^/]+)/releases/download/
    (?<tag>[^/]+)/
    (?<asset>[^/]+)\z
  }x

  def initialize(url, name, version, **meta)
    super

    parsed = url.match(RELEASE_ASSET)
    if parsed.nil?
      raise CurlDownloadStrategyError, "#{url} is not a GitHub release asset"
    end

    @repo = parsed[:repo]
    @tag = parsed[:tag]
    @asset = parsed[:asset]
  end

  def fetch(timeout: nil)
    if cached_location.exist?
      puts "Already downloaded: #{cached_location}"
    else
      ohai "Downloading #{url}"
      download

      # Homebrew's own convention: download to a temporary path and rename, so a
      # download that dies halfway leaves no file that looks complete.
      cached_location.dirname.mkpath
      temporary_path.rename(cached_location)
    end

    symlink_location.dirname.mkpath
    FileUtils.ln_sf cached_location.relative_path_from(symlink_location.dirname), symlink_location
  end

  private

  # Where `gh` is, spelled out.
  #
  # Homebrew scrubs the environment it builds in, and the PATH that survives is
  # not the one the operator has — so `gh` by name is `env: gh: No such file or
  # directory` even on a machine that has it. ORIGINAL_PATHS is the PATH as it
  # was before Homebrew touched it, which is where a `gh` the operator installed
  # actually lives.
  def gh
    @gh ||= which("gh", ORIGINAL_PATHS) ||
            [HOMEBREW_PREFIX/"bin/gh", "/opt/homebrew/bin/gh", "/usr/local/bin/gh"]
              .find { |path| File.executable?(path) } ||
            raise(CurlDownloadStrategyError,
                  "#{url} is in a private repository and needs the GitHub CLI to " \
                  "download: `brew install gh && gh auth login`")
  end

  def download
    system_command!(
      gh,
      args:    ["release", "download", @tag, "--repo", @repo,
                "--pattern", @asset, "--output", temporary_path.to_s, "--clobber"],
      timeout: nil,
    )
  rescue ErrorDuringExecution
    # What went wrong is on stderr already; what Homebrew wants back is the kind
    # of failure, so that a login that has expired reads as "this download did
    # not happen" rather than as a crash in a formula.
    raise CurlDownloadStrategyError, url
  end
end
