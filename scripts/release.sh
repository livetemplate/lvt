#!/usr/bin/env bash
set -euo pipefail

# Colors for output
RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
BLUE='\033[0;34m'
NC='\033[0m' # No Color

# Functions
log_info() { echo -e "${GREEN}✓${NC} $1"; }
log_warn() { echo -e "${YELLOW}⚠${NC} $1"; }
log_error() { echo -e "${RED}✗${NC} $1"; }
log_step() { echo -e "${BLUE}▸${NC} $1"; }

# Check prerequisites
check_prerequisites() {
    local missing=()

    command -v gh >/dev/null 2>&1 || missing+=("gh (GitHub CLI)")
    command -v go >/dev/null 2>&1 || missing+=("go")
    command -v jq >/dev/null 2>&1 || missing+=("jq (JSON processor)")
    command -v goreleaser >/dev/null 2>&1 || missing+=("goreleaser")

    if [ ${#missing[@]} -ne 0 ]; then
        log_error "Missing required tools: ${missing[*]}"
        echo ""
        echo "Install with:"
        echo "  macOS:   brew install gh go jq goreleaser"
        echo "  Linux:   apt-get install gh golang jq && go install github.com/goreleaser/goreleaser@latest"
        exit 1
    fi

    # Check GitHub CLI auth
    if ! gh auth status >/dev/null 2>&1; then
        log_error "GitHub CLI not authenticated. Run 'gh auth login' first"
        exit 1
    fi

    # Check optional tools
    if ! command -v git-chglog >/dev/null 2>&1; then
        log_warn "git-chglog not installed (optional). See: https://github.com/git-chglog/git-chglog#installation"
    fi
}

# Detect a release that was committed locally but never reached origin — a push
# or goreleaser failure after commit_and_tag. Left undetected, the next run reads
# the already-bumped VERSION and offers to bump *on top of it*, skipping a
# version in the published sequence and leaving local tags on a commit the
# remote has never seen. See livetemplate#500 for the same bug in core.
#
# This runs on every release while the state it catches is rare, so it fails
# toward "proceed with the normal release": any check it cannot complete returns
# 1 (not detected) rather than guessing. A false positive would block a healthy
# release; a false negative only restores the previous behaviour.
check_unpublished_release() {
    local branch=$1
    local version
    version=$(get_current_version)

    # Only meaningful when HEAD is this version's release commit.
    [ "$(git log -1 --pretty=%s 2>/dev/null)" = "chore(release): v$version" ] || return 1

    # Deciding this needs an up-to-date origin/$branch. Immediately after a
    # SUCCESSFUL release the HEAD subject and VERSION look identical to the
    # unpublished case, so the ancestry test below is the only thing telling
    # them apart — on a stale ref it would report a published release as
    # unpublished. A fetch that fails therefore means "cannot tell", not
    # "unpublished".
    git fetch --quiet origin "$branch" 2>/dev/null || return 1

    # An ancestor of the remote branch means it is published.
    if git merge-base --is-ancestor HEAD "refs/remotes/origin/$branch" 2>/dev/null; then
        return 1
    fi

    # Not an ancestor — but merge-base also fails when the ref is missing
    # entirely (a branch never pushed), which is not this bug.
    git rev-parse -q --verify "refs/remotes/origin/$branch" >/dev/null 2>&1 || return 1

    return 0
}

# Get current version
get_current_version() {
    if [ ! -f VERSION ]; then
        log_error "VERSION file not found"
        exit 1
    fi
    cat VERSION | tr -d '\n'
}

# Bump version
bump_version() {
    local current_version=$1
    local bump_type=$2

    IFS='.' read -r major minor patch <<< "$current_version"

    case $bump_type in
        major)
            major=$((major + 1))
            minor=0
            patch=0
            ;;
        minor)
            minor=$((minor + 1))
            patch=0
            ;;
        patch)
            patch=$((patch + 1))
            ;;
        *)
            echo "$bump_type"  # Allow custom version
            return
            ;;
    esac

    echo "${major}.${minor}.${patch}"
}

# Restore VERSION / CHANGELOG.md if the release aborts after they are written
# but before the release commit lands. Without this, an abort (a flaky test, a
# failed tag) leaves a dirty tree — and main() refuses to run on a dirty tree,
# so the retry is blocked until someone works out what to revert.
release_files_written=false
release_committed=false

restore_release_files() {
    [ "$release_files_written" = true ] || return 0
    [ "$release_committed" = false ] || return 0

    log_warn "Release aborted before committing — restoring the release files"

    # Restore from HEAD, not from the index: commit_and_tag stages both files
    # before committing, so if the commit itself fails they are already staged
    # and a plain `git checkout --` would restore them from the index — copying
    # the modified versions back over themselves.
    #
    # One path per invocation. `git checkout HEAD -- a b` resolves the pathspec
    # first and bails before touching the worktree if any entry is missing from
    # HEAD, so a single call would restore *neither* file when one is untracked.
    # That is reachable here: commit_and_tag guards CHANGELOG.md with `[ -f ]`,
    # so this script already allows for a repo without one. git's stderr is left
    # visible; a generic "couldn't restore" would send the next person down the
    # wrong trail.
    local f
    for f in VERSION CHANGELOG.md go.mod go.sum; do
        if git cat-file -e "HEAD:$f" 2>/dev/null; then
            git checkout HEAD -- "$f" || \
                log_warn "Could not restore $f; revert it by hand before retrying"
        elif [ -f "$f" ]; then
            # Absent from HEAD but on disk means this run created it: main()
            # refuses to start on a dirty tree and `git status --porcelain`
            # lists untracked files, so it cannot have pre-existed. Removing it
            # restores the exact pre-run state. Both steps are needed —
            # commit_and_tag may already have staged it, and a bare `rm` would
            # leave an "A " entry that still counts as dirty.
            git rm -f --quiet --ignore-unmatch -- "$f" 2>/dev/null || true
            rm -f "$f"
            log_warn "Removed $f, which this run created"
        fi
    done
}
trap restore_release_files EXIT

# The CLI requires the published lvt/components module. It cannot use a
# replace line, because `go install github.com/livetemplate/lvt@vX` refuses a
# go.mod that has one. Each release moves the requirement to the previous
# release's components tag, the newest one that is published at this point.
pin_components() {
    local version=$1
    log_step "Requiring lvt/components v$version"
    release_files_written=true
    GOWORK=off go get "github.com/livetemplate/lvt/components@v$version" || {
        log_error "Could not require components v$version, aborting release"
        exit 1
    }
}

# Update version files
update_versions() {
    local new_version=$1

    log_step "Updating VERSION file to $new_version"
    release_files_written=true
    echo "$new_version" > VERSION

    log_info "Version files updated to $new_version"
}

# Generate changelog
generate_changelog() {
    local new_version=$1
    local prev_tag=$(git describe --tags --abbrev=0 2>/dev/null || echo "")

    log_step "Generating changelog for v$new_version"

    if command -v git-chglog >/dev/null 2>&1 && [ -f ".chglog/config.yml" ]; then
        # Use git-chglog only when both the binary and its config are present
        log_info "Using git-chglog for changelog generation"
        git-chglog --next-tag "v$new_version" -o CHANGELOG.md || {
            log_error "git-chglog failed. Aborting to avoid releasing with a stale changelog."
            log_info "To skip changelog generation, remove .chglog/config.yml or uninstall git-chglog."
            exit 1
        }
    else
        # Simple changelog generation (git-chglog not installed or .chglog/config.yml not found)
        if command -v git-chglog >/dev/null 2>&1; then
            log_warn ".chglog/config.yml not found — using simple changelog generation"
        else
            log_warn "git-chglog not installed — using simple changelog generation"
        fi

        if [ -n "$prev_tag" ]; then
            {
                echo "# Changelog"
                echo ""
                echo "All notable changes to the LVT CLI will be documented in this file."
                echo ""
                echo "The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/),"
                echo "and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html)."
                echo ""
                echo "## [v$new_version] - $(date +%Y-%m-%d)"
                echo ""
                echo "### Changes"
                echo ""
                git log "$prev_tag"..HEAD --pretty=format:"- %s (%h)" --no-merges | grep -v "^- Merge " || true
                echo ""
                echo ""
                tail -n +7 CHANGELOG.md 2>/dev/null || true
            } > CHANGELOG.md.tmp
            mv CHANGELOG.md.tmp CHANGELOG.md
        else
            log_warn "No previous tag found, skipping changelog generation"
        fi
    fi
}

# Nested modules that get their own tag. Tagging, pushing and the recovery
# check all read this one list, so they cannot disagree. Test-only e2e
# modules are not published.
nested_gomods() {
    find . -name "go.mod" -not -path "./vendor/*" -not -path "./.git/*" -not -path "./.worktrees/*" -not -path "*/e2e/*" | grep -v "^\./go.mod$" | sort
}

# Commit and tag
commit_and_tag() {
    local new_version=$1

    log_step "Committing version bump"
    git add VERSION go.mod go.sum
    [ -f CHANGELOG.md ] && git add CHANGELOG.md
    git commit -m "chore(release): v$new_version

Release LVT CLI v$new_version

🤖 Generated with automated release script"

    # VERSION / CHANGELOG.md now live in a commit; restoring them on a later
    # failure would discard the release commit itself, so stand the guard down.
    release_committed=true

    log_step "Creating git tag v$new_version"
    git tag -a "v$new_version" -m "Release v$new_version"

    # Tag any nested Go modules (required by Go module proxy)
    while IFS= read -r gomod; do
        local subdir
        subdir=$(dirname "$gomod")
        subdir=${subdir#./}
        if [ "$subdir" != "." ]; then
            log_step "Creating nested module tag ${subdir}/v${new_version}"
            git tag -a "${subdir}/v${new_version}" -m "Release ${subdir}/v${new_version}"
        fi
    done < <(nested_gomods)

    log_info "Committed and tagged v$new_version"
}

# Build and test
build_and_test() {
    log_step "Running Go tests..."
    GOWORK=off go test ./... -timeout=120s || {
        log_error "Tests failed, aborting release"
        exit 1
    }
    log_info "Tests passed"

    # lvtpb is a nested module on a newer Go (PocketBase needs 1.27), so the
    # root `go test ./...` skips it. Its browser tests run in CI.
    log_step "Running lvtpb unit tests..."
    (cd lvtpb && GOWORK=off GOTOOLCHAIN=auto go test ./... -timeout=300s) || {
        log_error "lvtpb tests failed, aborting release"
        exit 1
    }
    (cd lvtpb/backup && GOWORK=off GOTOOLCHAIN=auto go test ./... -timeout=300s) || {
        log_error "lvtpb/backup tests failed, aborting release"
        exit 1
    }
    log_info "lvtpb tests passed"

    log_step "Building LVT CLI..."
    GOWORK=off go build -o /tmp/lvt . || {
        log_error "Build failed, aborting release"
        exit 1
    }
    log_info "CLI built successfully"
}

# Extract release notes from CHANGELOG
extract_release_notes() {
    local new_version=$1
    local notes_file="/tmp/release-notes-lvt-$new_version.md"

    if [ ! -f CHANGELOG.md ]; then
        log_warn "CHANGELOG.md not found, using default release notes"
        echo "Release v$new_version" > "$notes_file"
        echo "" >> "$notes_file"
        echo "LVT CLI - Code generator and development server for LiveTemplate" >> "$notes_file"
        echo "$notes_file"
        return
    fi

    # Extract notes for this version from CHANGELOG
    awk -v ver="$new_version" '
        /^## \[v/ {
            if (found) exit
            if ($0 ~ "\\[v"ver"\\]") {
                found=1
                next
            }
        }
        found && /^## \[v/ { exit }
        found { print }
    ' CHANGELOG.md > "$notes_file"

    # If empty, add default content
    if [ ! -s "$notes_file" ]; then
        log_warn "No changelog entries found for v$new_version, using default notes"
        echo "Release v$new_version" > "$notes_file"
        echo "" >> "$notes_file"
        echo "LVT CLI - Code generator and development server for LiveTemplate" >> "$notes_file"
    fi

    # Add installation instructions
    {
        echo ""
        echo "## Installation"
        echo ""
        echo "### Go Install"
        echo "\`\`\`bash"
        echo "go install github.com/livetemplate/lvt@v$new_version"
        echo "\`\`\`"
        echo ""
        echo "### Binary Download"
        echo "Download the appropriate binary for your platform from the assets below."
        echo ""
        echo "## Related Releases"
        echo ""
        echo "- Core Library: https://github.com/livetemplate/livetemplate"
        echo "- Client Library: https://github.com/livetemplate/client"
        echo "- Examples: https://github.com/livetemplate/examples"
    } >> "$notes_file"

    echo "$notes_file"
}

# Push and create GitHub release with GoReleaser
publish_github() {
    local new_version=$1
    local branch=$2

    log_step "Pushing commits and tags to GitHub (branch: $branch)"
    git push origin "$branch" || {
        log_error "Failed to push to origin. You may need to 'git pull --rebase origin $branch' first."
        log_error "After resolving, re-run the script or manually push:"
        log_error "  git push origin $branch && git push origin v$new_version"
        exit 1
    }
    git push origin "v$new_version"

    # Push nested module tags
    while IFS= read -r gomod; do
        local subdir
        subdir=$(dirname "$gomod")
        subdir=${subdir#./}
        if [ "$subdir" != "." ]; then
            git push origin "${subdir}/v${new_version}"
        fi
    done < <(nested_gomods)

    log_info "Pushed to GitHub"

    # Extract release notes
    log_step "Extracting release notes from CHANGELOG"
    local notes_file=$(extract_release_notes "$new_version")
    log_info "Release notes prepared"

    # Use GoReleaser to build and create release
    log_step "Building binaries and creating GitHub release with GoReleaser"
    GITHUB_TOKEN=$(gh auth token) goreleaser release --clean --release-notes "$notes_file" || {
        log_error "GoReleaser failed"
        exit 1
    }

    # Cleanup
    rm -f "$notes_file"

    log_info "GitHub release created: https://github.com/livetemplate/lvt/releases/tag/v$new_version"
}

# Dry run mode
dry_run() {
    local new_version=$1

    echo ""
    echo "🔍 DRY RUN MODE - No changes will be made"
    echo "========================================"
    echo ""

    log_info "Would require lvt/components v$(get_current_version)"
    log_info "Would update VERSION to: $new_version"
    log_info "Would generate CHANGELOG.md"
    log_info "Would run tests and build"
    log_info "Would commit with message: chore(release): v$new_version"
    log_info "Would create tag: v$new_version"
    log_info "Would push to GitHub"
    log_info "Would run GoReleaser to build binaries and create release"

    echo ""
    log_info "Dry run completed successfully"
    exit 0
}

# Main release function
main() {
    local dry_run_mode=false

    # Parse flags
    while [[ $# -gt 0 ]]; do
        case $1 in
            --dry-run)
                dry_run_mode=true
                shift
                ;;
            *)
                shift
                ;;
        esac
    done

    echo "🚀 LVT CLI Release Automation"
    echo "=============================="
    echo ""

    check_prerequisites

    # Check git status
    if [ -n "$(git status --porcelain)" ]; then
        log_error "Working directory is not clean. Commit or stash changes first."
        echo ""
        git status --short
        exit 1
    fi

    # Detect branch and pull latest
    local branch
    if ! branch=$(git symbolic-ref --short HEAD 2>/dev/null); then
        log_error "Repository is in a detached HEAD state. Please check out a branch before running this script."
        exit 1
    fi
    # Before pulling: a rebase would move the release commit out from under its
    # tags, leaving them on an orphaned commit.
    if check_unpublished_release "$branch"; then
        local pending t
        pending=$(get_current_version)
        echo ""
        log_error "v$pending is committed locally but has not reached origin/$branch"
        echo ""
        echo "A previous release committed and tagged v$pending, then failed before"
        echo "publishing it. Releasing again from here would bump on top of v$pending"
        echo "and skip it in the published sequence."
        echo ""
        echo "Finish that release first:"
        echo ""
        echo "  git push origin $branch"
        # Build the tag set this release SHOULD have — the main tag plus one per
        # nested Go module — mirroring commit_and_tag, then report each one.
        #
        # Deriving the expected set matters more than listing what exists.
        # commit_and_tag creates the main tag and then loops over nested modules,
        # so a failure partway through that loop leaves a PARTIAL set: main tag
        # present, a nested one missing. Asking only "did we find any tags?"
        # would take the push-what's-there path and never mention the missing
        # one — silently incomplete guidance, which is the same failure this
        # check exists to prevent, one level down.
        local expected=("v$pending") subdir gomod
        while IFS= read -r gomod; do
            subdir=$(dirname "$gomod")
            subdir=${subdir#./}
            [ "$subdir" != "." ] && expected+=("${subdir}/v$pending")
        done < <(nested_gomods)

        local t
        for t in "${expected[@]}"; do
            if git rev-parse -q --verify "refs/tags/$t" >/dev/null 2>&1; then
                echo "  git push origin $t"
            else
                echo "  git tag -a $t -m \"Release $t\"   # missing — tag step did not complete"
                echo "  git push origin $t"
            fi
        done
        echo ""
        echo "Then check whether the GitHub release and binaries exist:"
        echo ""
        echo "  gh release view v$pending"
        echo ""
        echo "If it reports no release, goreleaser never ran — re-run it from a"
        echo "clean tree at that tag (see publish_github in this script)."
        echo ""
        echo "Once v$pending is published, re-run this script for the next version."
        exit 1
    fi

    if [ "$dry_run_mode" = true ]; then
        log_info "[dry-run] Would pull latest from origin/$branch"
    else
        log_step "Pulling latest changes from origin/$branch"
        git pull --rebase origin "$branch" || {
            log_error "Failed to pull latest changes. Resolve conflicts and try again."
            exit 1
        }
        log_info "Up to date with origin/$branch"
        log_info "Current HEAD: $(git log -1 --oneline)"
    fi

    # Get current version
    current_version=$(get_current_version)
    log_info "Current version: $current_version"

    # Ask for version bump type
    echo ""
    echo "Select version bump type:"
    echo "  1) patch (bug fixes)   → $(bump_version "$current_version" patch)"
    echo "  2) minor (new feature) → $(bump_version "$current_version" minor)"
    echo "  3) major (breaking)    → $(bump_version "$current_version" major)"
    echo "  4) custom version"
    echo ""
    read -rp "Enter choice [1-4]: " choice

    case $choice in
        1) new_version=$(bump_version "$current_version" patch) ;;
        2) new_version=$(bump_version "$current_version" minor) ;;
        3) new_version=$(bump_version "$current_version" major) ;;
        4)
            read -rp "Enter custom version (e.g. 1.2.3): " new_version
            if ! [[ $new_version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
                log_error "Invalid version format. Must be MAJOR.MINOR.PATCH"
                exit 1
            fi
            ;;
        *)
            log_error "Invalid choice"
            exit 1
            ;;
    esac

    echo ""
    log_info "New version will be: $new_version"

    echo ""
    echo "This will:"
    echo "  • Update VERSION file"
    echo "  • Generate/update CHANGELOG.md"
    echo "  • Run all tests and builds"
    echo "  • Commit and tag v$new_version"
    echo "  • Push to GitHub"
    echo "  • Build multi-platform binaries with GoReleaser"
    echo "  • Create GitHub release with binaries"
    echo ""

    if [ "$dry_run_mode" = true ]; then
        dry_run "$new_version"
    fi

    read -rp "Continue? [y/N]: " confirm

    if [[ ! $confirm =~ ^[Yy]$ ]]; then
        log_warn "Release cancelled"
        exit 0
    fi

    echo ""
    log_info "Starting release process..."
    echo ""

    # Execute release steps. Tests run before VERSION is written: the
    # only Go code reading the VERSION file is getCurrentVersion(), which no
    # test exercises (and which resolves to "unknown" under `go test` anyway,
    # since it reads a relative path from the package directory). So the bump
    # cannot change the result, and a failure — a flaky test especially — leaves
    # the tree untouched instead of half-bumped.
    pin_components "$current_version"
    build_and_test
    update_versions "$new_version"
    generate_changelog "$new_version"
    commit_and_tag "$new_version"
    publish_github "$new_version" "$branch"

    echo ""
    echo "================================================"
    log_info "✨ Release v$new_version completed successfully!"
    echo "================================================"
    echo ""
    echo "📦 Published artifacts:"
    echo "  • GitHub: https://github.com/livetemplate/lvt/releases/tag/v$new_version"
    echo "  • Go:     go install github.com/livetemplate/lvt@v$new_version"
    echo ""
    echo "📝 Next steps:"
    echo "  • Verify the release on GitHub"
    echo "  • Test binary downloads"
    echo "  • Update examples to use new version"
    echo "  • Announce the release"
}

main "$@"
