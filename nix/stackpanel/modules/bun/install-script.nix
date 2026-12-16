# Install in the current workspace. A forced update leaves another module's
# checksum alone when that module manages installation on shell entry.
{
  pkgs,
  lib,
  bunPkg,
  install,
  force,
  writeChecksum ? true,
}:
let
  textLockfile = lib.versionAtLeast bunPkg.version "1.2";
  lockfile = if textLockfile then "bun.lock" else "yarn.lock";
  flags = [ (if textLockfile then "--save-text-lockfile" else "--yarn") ]
    ++ lib.optional install.offline "--offline";
in
''
  if [[ ! -f package.json ]]; then
    echo "No package.json in $PWD; run 'bun init' to create one." >&2
    exit 0
  fi

  ${lib.optionalString (!force || writeChecksum) ''
    stamp=node_modules/${lockfile}.checksum
    fingerprint() {
      local digest
      digest=$(${pkgs.coreutils}/bin/sha256sum ${lockfile}) || return 1
      printf '%s:%s\n' ${lib.escapeShellArg bunPkg.version} "''${digest%% *}"
    }
  ''}
  ${lib.optionalString (!force) ''
    if [[ -f ${lockfile} && -s $stamp ]]; then
      current=$(fingerprint)
      if [[ $current == "$(<"$stamp")" ]]; then exit 0; fi
    fi
  ''}

  if ! ${bunPkg}/bin/bun install ${lib.escapeShellArgs flags}; then
    echo "Bun install failed in $PWD; no install recorded. Run 'bun install' to retry." >&2
    exit 1
  fi
  ${lib.optionalString writeChecksum ''
    # The first install may have created or updated the lockfile. Only stamp
    # the successful result so an offline/cache failure is retried next entry.
    if [[ -f ${lockfile} ]]; then
      mkdir -p node_modules
      fingerprint > "$stamp"
    fi
  ''}
''
