# Install in the current workspace. A forced update leaves another module's
# checksum alone when that module manages installation on shell entry.
#
# cacheMode = "shell": use the Nix cache path supplied to shell-hook.nix.
# cacheMode = "env": read STACKPANEL_BUN_CACHE_DIR at runtime.  The update
# hook uses this mode, so its descriptor contains no evaluation-time reference
# to a (potentially expensive) bunDeps derivation.
{
  pkgs,
  lib,
  bunPkg,
  force,
  writeChecksum ? true,
  cacheMode ? "env",
  bunCacheDir ? null,
  bunInstallFlags ? null,
  syncBunNix ? false,
}:
let
  textLockfile = lib.versionAtLeast bunPkg.version "1.2";
  lockfile = if textLockfile then "bun.lock" else "yarn.lock";
  defaultCacheFlags = [
    "--linker=isolated"
  ] ++ lib.optional pkgs.stdenv.hostPlatform.isDarwin "--backend=symlink" ++ [
    "--frozen-lockfile"
    "--offline"
    "--ignore-scripts"
  ];
  defaultPlainFlags = [ (if textLockfile then "--save-text-lockfile" else "--yarn") ];
  cachedFlags = if bunInstallFlags != null then bunInstallFlags else defaultCacheFlags;
  plainFlags = if bunInstallFlags != null then bunInstallFlags else defaultPlainFlags;

  cacheSource =
    if cacheMode == "shell" then lib.escapeShellArg (if bunCacheDir != null then bunCacheDir else "")
    else ''"''${STACKPANEL_BUN_CACHE_DIR:-}"'';
in
''
  if [[ ! -f package.json ]]; then
    echo "No package.json in $PWD; run 'bun init' to create one." >&2
    exit 0
  fi

  cache_src=${cacheSource}

  cache_mode=plain
  if [[ -n $cache_src && -d $cache_src ]]; then
    cache_mode=cached
  elif [[ -n $cache_src ]]; then
    echo "Bun cache directory was not found: $cache_src" >&2
    cache_src=
  fi

  if [[ $cache_mode == cached ]]; then
    install_flags=(${lib.escapeShellArgs cachedFlags})
    cache_root=''${STACKPANEL_STATE_DIR:-$PWD/.stack/profile}/bun-cache
    ${pkgs.coreutils}/bin/mkdir -p "$cache_root"
    # Serialize install and prune together: another shell may need the old
    # stage until its node_modules symlinks have been replaced. The OS drops
    # the lock if this process is interrupted, including by the hook watchdog.
    exec 9>"$cache_root/.lock"
    ${lib.getExe pkgs.flock} 9
  else
    install_flags=(${lib.escapeShellArgs plainFlags})
  fi

  ${lib.optionalString (!force || writeChecksum) ''
    stamp=node_modules/${lockfile}.checksum
    fingerprint() {
      local cache_stamp lock_digest
      lock_digest=$(${pkgs.coreutils}/bin/sha256sum ${lockfile}) || return 1
      lock_digest=''${lock_digest%% *}
      if [[ $cache_mode == cached ]]; then
        cache_stamp=$cache_src
      else
        cache_stamp=plain
      fi
      ${pkgs.coreutils}/bin/printf '%s:%s:%s:%s\n' ${lib.escapeShellArg bunPkg.version} "$lock_digest" "$cache_stamp" "''${install_flags[*]}"
    }
  ''}
  ${lib.optionalString (!force) ''
    if [[ -f ${lockfile} && -s $stamp ]]; then
      current=$(fingerprint)
      if [[ $current == "$(<"$stamp")" ]]; then exit 0; fi
    fi
  ''}

  install_status=0
  if [[ $cache_mode == cached ]]; then
    # Bun writes cache metadata, so stage the immutable store cache into a
    # persistent writable directory.  cp -r without -L preserves the links to
    # share/bun-packages in the store.  Key staging by the complete cache
    # path rather than any directory component, which every fetchBunDeps
    # derivation shares.
    cache_key=$(printf '%s' "$cache_src" | ${pkgs.coreutils}/bin/sha256sum)
    cache_key=''${cache_key%% *}
    staged_cache=$cache_root/$cache_key
    remove_stage() {
      # An interrupted copy may still have read-only store directory modes.
      if [[ ''${1##*/} == .tmp-* && -d $1 && ! -L $1 ]]; then
        ${pkgs.coreutils}/bin/chmod -R u+w -- "$1"
      fi
      ${pkgs.coreutils}/bin/rm -rf -- "$1"
    }
    if [[ ! -d $staged_cache ]]; then
      (
        staged_tmp=$cache_root/.tmp-$cache_key-$$
        trap 'remove_stage "$staged_tmp"' EXIT
        remove_stage "$staged_tmp"
        ${pkgs.coreutils}/bin/mkdir "$staged_tmp"
        ${pkgs.coreutils}/bin/cp -R "$cache_src/." "$staged_tmp"
        ${pkgs.coreutils}/bin/chmod -R u+w "$staged_tmp"
        ${pkgs.coreutils}/bin/mv "$staged_tmp" "$staged_cache"
      )
    fi
    # Lifecycle scripts must not pass our lock on to a background process.
    BUN_INSTALL_CACHE_DIR="$staged_cache" ${bunPkg}/bin/bun install "''${install_flags[@]}" 9>&- || install_status=$?
  else
    ${bunPkg}/bin/bun install "''${install_flags[@]}" || install_status=$?
  fi
  if [[ $install_status -ne 0 ]]; then
    if [[ $cache_mode == plain ]]; then
      echo "Bun install failed in $PWD; no install recorded. Run 'bun install' to retry." >&2
      exit "$install_status"
    fi
    echo "Cached Bun install failed (exit $install_status); no install recorded and no old cache pruned." >&2
  fi

  ${lib.optionalString syncBunNix ''
    # An offline install may have failed precisely because the lock changed.
    # Convert that lock before asking the user to rebuild the shell's cache.
    if [[ -f bun.lock ]] && { [[ -f bun.nix ]] || [[ -n $cache_src ]]; }; then
      tmp_bun_nix=$(mktemp bun.nix.XXXXXX)
      trap 'rm -f -- "$tmp_bun_nix"' EXIT
      if ! ${pkgs.bun2nix}/bin/bun2nix -o "$tmp_bun_nix"; then
        echo "bun2nix failed; bun.nix was left unchanged. Check bun.lock, then run 'bun2nix -o bun.nix'." >&2
        exit 1
      fi
      if [[ ! -f bun.nix ]] || ! ${pkgs.diffutils}/bin/cmp -s "$tmp_bun_nix" bun.nix; then
        ${pkgs.coreutils}/bin/chmod 0644 "$tmp_bun_nix"
        ${pkgs.coreutils}/bin/mv "$tmp_bun_nix" bun.nix
        echo "Synced bun.nix from bun.lock."
        if [[ $install_status -eq 0 ]]; then
          echo "If new, run 'git add bun.nix'. Reload the devshell ('direnv reload') to build the updated cache."
        fi
      fi
    fi
  ''}

  if [[ $install_status -ne 0 ]]; then
    ${lib.optionalString (!syncBunNix) ''
      echo "If bun.lock changed, run 'bun2nix -o bun.nix' in the workspace." >&2
    ''}
    echo "If bun.nix is new, run 'git add bun.nix'. Run 'direnv reload' or re-enter the devshell to use the updated cache, then re-run 'stack update'; or run plain 'bun install' directly." >&2
    exit "$install_status"
  fi
  if [[ $cache_mode == cached ]]; then
    for stale_cache in "$cache_root"/* "$cache_root"/.tmp-*; do
      if [[ -d $stale_cache && $stale_cache != "$staged_cache" ]]; then
        remove_stage "$stale_cache"
      fi
    done
  fi
  ${lib.optionalString writeChecksum ''
    if [[ -f ${lockfile} ]]; then
      ${pkgs.coreutils}/bin/mkdir -p node_modules
      fingerprint > "$stamp"
    fi
  ''}
''
