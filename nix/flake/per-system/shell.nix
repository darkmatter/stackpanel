# ==============================================================================
# per-system/shell.nix — Build devShells.default from evaluated stackpanel config
# ==============================================================================
{
  pkgs,
  lib,
  eval,
  extraPackages ? [ ],
  preludeThemes ? { },
}:
let
  inherit (eval)
    spConfig
    allPackages
    stackpanelSerializable
    allSerializedPackages
    ;
  devshellOutputs = spConfig.devshell;

  hooks =
    devshellOutputs.hooks or {
      before = [ ];
      main = [ ];
      after = [ ];
    };

  timingEnabled = (spConfig.debug or false) || (devshellOutputs.timing or false);
  defaultHookTimeout = devshellOutputs.hookTimeout or 5;

  hexDigit =
    ch:
    {
      "0" = 0;
      "1" = 1;
      "2" = 2;
      "3" = 3;
      "4" = 4;
      "5" = 5;
      "6" = 6;
      "7" = 7;
      "8" = 8;
      "9" = 9;
      "a" = 10;
      "b" = 11;
      "c" = 12;
      "d" = 13;
      "e" = 14;
      "f" = 15;
      "A" = 10;
      "B" = 11;
      "C" = 12;
      "D" = 13;
      "E" = 14;
      "F" = 15;
    }
    .${ch};
  hexByte = s: (hexDigit (builtins.substring 0 1 s)) * 16 + (hexDigit (builtins.substring 1 1 s));
  hexToAnsi =
    hex:
    let
      clean = lib.removePrefix "#" hex;
      r = toString (hexByte (builtins.substring 0 2 clean));
      g = toString (hexByte (builtins.substring 2 2 clean));
      b = toString (hexByte (builtins.substring 4 2 clean));
    in
    "\\033[38;2;${r};${g};${b}m";

  # Prelude/Particles "minted" palette (fallback & default when prelude.theme is null).
  defaultMintedTheme = {
    fg = "#979db5";
    muted = "#6a6c85";
    dim = "#4a5085";
    secondary = "#24243f";
    accent = "#f2cdcd";
    accent2 = "#cc99ff";
    success = "#b7ce99";
    warning = "#f2c17d";
    error = "#ee848e";
  };
  requestedThemeName =
    let
      t = (spConfig.prelude or { }).theme or null;
    in
    if t != null && t != "" then t else "minted";
  activeTheme =
    if preludeThemes ? ${requestedThemeName} then
      preludeThemes.${requestedThemeName}
    else
      defaultMintedTheme;
  tracePalette =
    let
      isMinted = requestedThemeName == "minted";
    in
    {
      bar = hexToAnsi (if isMinted then activeTheme.accent2 else activeTheme.accent);
      track = hexToAnsi (activeTheme.secondary or "#24243f");
      dim = hexToAnsi (activeTheme.muted or "#6a6c85");
      text = hexToAnsi (activeTheme.fg or "#979db5");
      header = hexToAnsi (if isMinted then activeTheme.accent else activeTheme.accent2);
      ok = hexToAnsi (activeTheme.success or "#b7ce99");
      warn = hexToAnsi (activeTheme.warning or "#f2c17d");
      err = hexToAnsi (activeTheme.error or "#ee848e");
    };

  # Watchdog executed per hook when a timeout is active. It sleeps for
  # timeout_s and, if still alive, terminates all descendant processes of the
  # hook's bash shell (excluding itself) so exports/PATH/functions stay in the
  # current shell while blocking external commands cannot stall shell entry.
  hookWatchdog = pkgs.writeShellScript "stackpanel-hook-watchdog" ''
    parent_pid="$1"
    timeout_s="$2"
    flag_file="$3"
    self_pid="$$"

    sleep_pid=""
    cleanup() {
      if [[ -n "$sleep_pid" ]]; then
        kill "$sleep_pid" 2>/dev/null || true
      fi
      exit 0
    }
    trap cleanup TERM INT HUP

    ${pkgs.coreutils}/bin/sleep "$timeout_s" &
    sleep_pid=$!
    wait "$sleep_pid" 2>/dev/null || exit 0
    sleep_pid=""

    kill_tree() {
      local sig="$1"
      local targets
      targets="$(
        (${pkgs.procps}/bin/ps -eo pid=,ppid= 2>/dev/null || /bin/ps -eo pid=,ppid= 2>/dev/null || true) |
        ${pkgs.gawk}/bin/awk -v root="$parent_pid" -v skip="$self_pid" '
          { kids[$2] = kids[$2] " " $1 }
          END {
            q[1] = root; head = 1; tail = 1;
            while (head <= tail) {
              cur = q[head++];
              n = split(kids[cur], arr, " ");
              for (i = 1; i <= n; i++) {
                p = arr[i];
                if (p != "" && p != skip && !seen[p]++) {
                  out = (out == "" ? p : out " " p);
                  q[++tail] = p;
                }
              }
            }
            if (out != "") print out;
          }
        '
      )"

      if [[ -n "$targets" ]]; then
        if [[ -n "$flag_file" ]]; then
          printf '%s\n' "$timeout_s" > "$flag_file" 2>/dev/null || true
        fi
        # shellcheck disable=SC2086
        kill "-$sig" $targets 2>/dev/null || true
        return 0
      fi
      return 1
    }

    if kill_tree TERM; then
      ${pkgs.coreutils}/bin/sleep 0.3 &
      sleep_pid=$!
      wait "$sleep_pid" 2>/dev/null || exit 0
      sleep_pid=""
      kill_tree KILL || true

      # If a timed-out hook has subsequent commands guarded by `|| true`
      # (e.g. multiple sequential network calls), keep terminating follow-up
      # children until _sp_trace_end stops this watchdog.
      loops=0
      while (( loops < 25 )); do
        ${pkgs.coreutils}/bin/sleep 0.2 &
        sleep_pid=$!
        wait "$sleep_pid" 2>/dev/null || exit 0
        sleep_pid=""
        kill_tree KILL || true
        loops=$(( loops + 1 ))
      done
    fi
  '';

  trim = lib.strings.trim;

  truncateLabel =
    maxLen: s:
    if builtins.stringLength s > maxLen then
      "${builtins.substring 0 (maxLen - 1) s}…"
    else
      s;

  # Strip /nix/store/<32-char-hash>- prefixes so commands like
  # "/nix/store/...-stackpanel-0.1.0/bin/stack preflight run" read cleanly.
  cleanStorePath =
    line:
    let
      binMatch = builtins.match "^(.*)/nix/store/[a-z0-9]{32}-[^/[:space:]]+/bin/([^[:space:]]+)(.*)$" line;
      drvMatch = builtins.match "^(.*)/nix/store/[a-z0-9]{32}-([^[:space:]]+)(.*)$" line;
    in
    if binMatch != null then
      trim "${builtins.elemAt binMatch 0}${builtins.elemAt binMatch 1}${builtins.elemAt binMatch 2}"
    else if drvMatch != null then
      trim "${builtins.elemAt drvMatch 0}${builtins.elemAt drvMatch 1}${builtins.elemAt drvMatch 2}"
    else
      line;

  isBoilerplateLine =
    l:
    l == ""
    || l == "("
    || l == ")"
    || l == "{"
    || l == "}"
    || l == ":"
    || l == "true"
    || lib.hasPrefix "set -" l
    || lib.hasPrefix "set +" l
    || lib.hasPrefix "# syntax:" l
    || lib.hasPrefix "# stackpanel-timeout:" l
    || builtins.match "^#[-= ]*$" l != null;

  inferHookLabel =
    hookStr:
    let
      raw = builtins.unsafeDiscardStringContext hookStr;
      lines = map trim (lib.splitString "\n" raw);
      explicit = lib.findFirst (l: lib.hasPrefix "# stackpanel-hook:" l) null lines;
      meaningful = lib.filter (l: !(isBoilerplateLine l)) lines;
      firstComment = lib.findFirst (l: lib.hasPrefix "#" l) null meaningful;
      firstCmd = lib.findFirst (l: !(lib.hasPrefix "#" l)) null meaningful;
      rawLabel =
        if explicit != null then
          trim (lib.removePrefix "# stackpanel-hook:" explicit)
        else if firstComment != null then
          trim (lib.removePrefix "#" firstComment)
        else if firstCmd != null then
          cleanStorePath firstCmd
        else
          "hook";
    in
    truncateLabel 56 rawLabel;

  # Per-hook timeout opt-in via `# stackpanel-timeout: <seconds>` or
  # `# stackpanel-timeout: none`. Empty string means use the default timeout.
  inferHookTimeout =
    hookStr:
    let
      raw = builtins.unsafeDiscardStringContext hookStr;
      lines = map trim (lib.splitString "\n" raw);
      explicit = lib.findFirst (l: lib.hasPrefix "# stackpanel-timeout:" l) null lines;
      val =
        if explicit != null then
          lib.toLower (trim (lib.removePrefix "# stackpanel-timeout:" explicit))
        else
          "";
    in
    if explicit == null || val == "" then
      ""
    else if val == "none" || val == "off" || val == "0" || val == "false" then
      "0"
    else
      val;

  wrapWithTracer =
    hookId: hookStr:
    let
      label = inferHookLabel hookStr;
      timeoutOpt = inferHookTimeout hookStr;
      qId = lib.escapeShellArg hookId;
      qLabel = lib.escapeShellArg label;
      qTimeout = lib.escapeShellArg timeoutOpt;
    in
    ''
      _sp_trace_begin ${qId} ${qLabel} ${qTimeout}
      ${hookStr}
      _sp_trace_end ${qId} ${qLabel} $?
    '';

  nonEmptyHooks = lib.filter (hookStr: trim (builtins.unsafeDiscardStringContext hookStr) != "");
 beforeHooks = nonEmptyHooks hooks.before;
  mainHooks = nonEmptyHooks hooks.main;
  afterHooks = nonEmptyHooks hooks.after;
  totalHooks = builtins.length beforeHooks + builtins.length mainHooks + builtins.length afterHooks;

  tracedHookList =
    phase: hooks':
    lib.imap0 (idx: hookStr: wrapWithTracer "${phase}[${toString idx}]" hookStr) hooks';

  stackpanelHook = lib.concatStringsSep "\n\n" (
    lib.flatten [
      (tracedHookList "before" beforeHooks)
      (tracedHookList "main" mainHooks)
      (tracedHookList "after" afterHooks)
    ]
  );

  profileEnabled = devshellOutputs.profile.enable or false;
  profileDrv = devshellOutputs.profile.package or null;
  shellPackages =
    (if profileEnabled && profileDrv != null then [ profileDrv ] else allPackages) ++ extraPackages;
  allEnv = devshellOutputs.env or { };

  shellHookContent = ''
    # ================================================================
    # Stackpanel Shell Hook (wrapper)
    # Generated by: nix/flake/per-system/shell.nix
    # ================================================================

    __stackpanel_shell_hook_main() {
      if [[ -n "''${__STACKPANEL_HOOK_RAN:-}" ]]; then
        return 0
      fi
      __STACKPANEL_HOOK_RAN=1

      local _sp_trace_default=${if timingEnabled then "1" else "0"}
      local _sp_trace="$_sp_trace_default"
      local _sp_xtrace="0"
      case "''${STACKPANEL_TRACE:-}" in
        0|false|off|no) _sp_trace="0" ;;
        1|true|on|yes)  _sp_trace="1" ;;
        2|xtrace|verbose) _sp_trace="1"; _sp_xtrace="1" ;;
        "")
          if [[ "''${STACKPANEL_DEBUG:-}" == "1" ]]; then
            _sp_trace="1"
          fi
          ;;
      esac

      local _sp_trace_slow_ms="''${STACKPANEL_TRACE_SLOW_MS:-250}"
      local _sp_trace_very_slow_ms=1000
      local _sp_default_timeout="${toString defaultHookTimeout}"
      local _sp_timeout_disabled="0"
      case "''${STACKPANEL_HOOK_TIMEOUT:-}" in
        0|none|off|false)
          _sp_default_timeout="0"
          _sp_timeout_disabled="1"
          ;;
        "") ;;
        *)
          _sp_default_timeout="$STACKPANEL_HOOK_TIMEOUT"
          ;;
      esac

      local _sp_had_monitor=0
      if [[ $- == *m* ]]; then
        _sp_had_monitor=1
        set +m
      fi

      local _sp_trace_color="0"
      if [[ ( -t 2 && -z "''${NO_COLOR:-}" ) || -n "''${CLICOLOR_FORCE:-}" ]]; then
        _sp_trace_color="1"
      fi

      local _sp_live_bar="0"
      if [[ "$_sp_trace" == "1" && "$_sp_xtrace" != "1" && -t 2 && "''${TERM:-dumb}" != "dumb" ]]; then
        _sp_live_bar="1"
      fi

      local _sp_c_reset="" _sp_c_dim="" _sp_c_text="" _sp_c_bar="" _sp_c_track="" _sp_c_green="" _sp_c_amber="" _sp_c_red="" _sp_c_err_bold="" _sp_c_cyan="" _sp_c_bold=""
      if [[ "$_sp_trace_color" == "1" ]]; then
        _sp_c_reset=$'\033[0m'
        _sp_c_dim=$'${tracePalette.dim}'
        _sp_c_text=$'${tracePalette.text}'
        _sp_c_bar=$'${tracePalette.bar}'
        _sp_c_track=$'${tracePalette.track}'
        _sp_c_green=$'${tracePalette.ok}'
        _sp_c_amber=$'${tracePalette.warn}'
        _sp_c_red=$'${tracePalette.err}'
        _sp_c_err_bold=$'\033[1m${tracePalette.err}'
        _sp_c_cyan=$'${tracePalette.header}'
        _sp_c_bold=$'\033[1m'
      fi

      local _sp_hook_start_ms=0
      local _sp_step_start_ms=0
      local _sp_step_timeout="0"
      local _sp_shell_pid="''${BASHPID:-$$}"
      local _sp_total_hooks=${toString totalHooks}
      local _sp_step_idx=0
      local _sp_step_width=''${#_sp_total_hooks}
      local _sp_wd_pid=""
      local _sp_wd_flag=""
      if [[ "$_sp_timeout_disabled" != "1" ]]; then
        _sp_wd_flag="$(${pkgs.coreutils}/bin/mktemp 2>/dev/null || true)"
      fi
      local _sp_tty_fd=""
      local _sp_hook_out=""
      local _sp_term_cols=80
      local _sp_injected_clicolor="0"
      local _sp_injected_columns="0"
      local _sp_bar_visible="0"
      if [[ "$_sp_live_bar" == "1" ]]; then
        local _sp_stty_size=""
        _sp_stty_size="$(${pkgs.coreutils}/bin/stty size <&2 2>/dev/null || true)"
        if [[ "$_sp_stty_size" =~ ^[0-9]+[[:space:]]+([0-9]+)$ ]] && (( BASH_REMATCH[1] > 0 )); then
          _sp_term_cols="''${BASH_REMATCH[1]}"
        elif [[ "''${COLUMNS:-}" =~ ^[0-9]+$ ]] && (( COLUMNS > 0 )); then
          _sp_term_cols="$COLUMNS"
        fi
        _sp_hook_out="$(${pkgs.coreutils}/bin/mktemp 2>/dev/null || true)"
        if [[ -n "$_sp_hook_out" ]]; then
          exec {_sp_tty_fd}>&2
          if [[ "$_sp_trace_color" == "1" && -z "''${CLICOLOR_FORCE+x}" ]]; then
            export CLICOLOR_FORCE=1
            _sp_injected_clicolor="1"
          fi
          if [[ -z "''${COLUMNS+x}" ]]; then
            export COLUMNS="$_sp_term_cols"
            _sp_injected_columns="1"
          fi
        else
          _sp_live_bar="0"
        fi
      fi
      local _sp_saved_ps4=""
      local -a _sp_trace_records=()

      _sp_now_ms() {
        if [[ -n "''${EPOCHREALTIME:-}" ]]; then
          local ts="''${EPOCHREALTIME/,/.}"
          local sec="''${ts%%.*}"
          local frac="''${ts#*.}000"
          printf '%s%s' "$sec" "''${frac:0:3}"
        else
          date +%s000
        fi
      }

      _sp_fmt_ms() {
        local ms="''${1:-0}"
        if (( ms < 1000 )); then
          printf '%dms' "$ms"
        else
          printf '%d.%02ds' $(( ms / 1000 )) $(( (ms % 1000) / 10 ))
        fi
      }

      _sp_progress_bar() {
        local done_n="''${1:-0}"
        local step_n="''${2:-0}"
        local total="''${_sp_total_hooks:-1}"
        if (( total <= 0 )); then
          total=1
        fi
        local width=16
        local filled=$(( (done_n * width) / total ))
        if (( filled > width )); then
          filled=$width
        elif (( filled < 0 )); then
          filled=0
        fi
        local empty=$(( width - filled ))
        local pct=$(( (done_n * 100) / total ))
        local fill_str="" empty_str="" i
        for (( i = 0; i < filled; i++ )); do fill_str+="█"; done
        for (( i = 0; i < empty; i++ )); do empty_str+="░"; done
        printf '%s[%s%s%s%s%s %*d/%d %3d%%]%s' \
          "$_sp_c_dim" \
          "$_sp_c_bar" "$fill_str" \
          "$_sp_c_track" "$empty_str" \
          "$_sp_c_dim" \
          "$_sp_step_width" "$step_n" "$total" "$pct" \
          "$_sp_c_reset"
      }

      _sp_clear_bar() {
        if [[ "$_sp_bar_visible" == "1" && -n "$_sp_tty_fd" ]]; then
          printf '\r\033[2K' >&"$_sp_tty_fd"
          _sp_bar_visible="0"
        fi
      }

      _sp_draw_bar() {
        local done_n="$1"
        local step_n="$2"
        local color="$3"
        local sym="$4"
        local id="$5"
        local msg="$6"
        local bar
        bar="$(_sp_progress_bar "$done_n" "$step_n")"
        # Fixed visible prefix width: "[" + 16 + " " + w + "/" + w + " " + 3 + "%] " + sym(2) + " " + id(10) + " "
        local prefix_w=$(( 40 + 2 * _sp_step_width ))
        local max_msg=$(( _sp_term_cols - prefix_w - 1 ))
        if (( max_msg < 6 )); then
          printf '\r\033[2K%s %s%s %-10s%s' "$bar" "$color" "$sym" "$id" "$_sp_c_reset" >&"$_sp_tty_fd"
        else
          if (( ''${#msg} > max_msg )); then
            msg="''${msg:0:$(( max_msg - 1 ))}…"
          fi
          printf '\r\033[2K%s %s%s %-10s %s%s' "$bar" "$color" "$sym" "$id" "$msg" "$_sp_c_reset" >&"$_sp_tty_fd"
        fi
        _sp_bar_visible="1"
      }

      _sp_trace_begin() {
        local id="$1"
        local label="$2"
        local timeout_override="''${3:-}"

        _sp_step_idx=$(( _sp_step_idx + 1 ))

        local eff_timeout="$_sp_default_timeout"
        if [[ "$_sp_timeout_disabled" == "1" ]]; then
          eff_timeout="0"
        elif [[ -n "$timeout_override" ]]; then
          eff_timeout="$timeout_override"
        fi
        _sp_step_timeout="$eff_timeout"

        if [[ "$_sp_trace" == "1" ]]; then
          _sp_step_start_ms="$(_sp_now_ms)"
          local t_note=""
          if [[ -n "$timeout_override" && "$timeout_override" != "$_sp_default_timeout" ]]; then
            if [[ "$timeout_override" == "0" ]]; then
              t_note=" [timeout: none]"
            else
              t_note=" [timeout: ''${timeout_override}s]"
            fi
          fi
          if [[ "$_sp_live_bar" == "1" ]]; then
            _sp_draw_bar $(( _sp_step_idx - 1 )) "$_sp_step_idx" "$_sp_c_text" "▸" "$id" "''${label}''${t_note}"
            : > "$_sp_hook_out" 2>/dev/null || true
            exec 1>"$_sp_hook_out" 2>&1
          elif [[ "$_sp_xtrace" == "1" ]]; then
            local bar
            bar="$(_sp_progress_bar $(( _sp_step_idx - 1 )) "$_sp_step_idx")"
            printf '%s %s▸ %-10s %s%s%s\n' "$bar" "$_sp_c_text" "$id" "$label" "$t_note" "$_sp_c_reset"
          fi
        fi

        _sp_wd_pid=""
        if [[ -n "$_sp_wd_flag" && "$eff_timeout" != "0" && "$eff_timeout" =~ ^[0-9]+(\.[0-9]+)?$ ]]; then
          : > "$_sp_wd_flag" 2>/dev/null || true
          ${hookWatchdog} "$_sp_shell_pid" "$eff_timeout" "$_sp_wd_flag" </dev/null >/dev/null 2>/dev/null &
          _sp_wd_pid="$!"
        fi

        if [[ "$_sp_xtrace" == "1" ]]; then
          _sp_saved_ps4="''${PS4:-+ }"
          PS4="''${_sp_c_dim}[xtrace ''${id}]''${_sp_c_reset} + "
          set -x
        fi
        return 0
      }

      _sp_trace_end() {
        local id="$1"
        local label="$2"
        local rc="''${3:-0}"
        if [[ "$_sp_xtrace" == "1" ]]; then
          set +x
          PS4="$_sp_saved_ps4"
        fi

        local timed_out="0"
        local timed_out_s=""
        if [[ -n "$_sp_wd_pid" ]]; then
          kill "$_sp_wd_pid" 2>/dev/null || true
          wait "$_sp_wd_pid" 2>/dev/null || true
          _sp_wd_pid=""
        fi
        if [[ -n "$_sp_wd_flag" && -s "$_sp_wd_flag" ]]; then
          timed_out="1"
          IFS= read -r timed_out_s < "$_sp_wd_flag" 2>/dev/null || true
          : > "$_sp_wd_flag" 2>/dev/null || true
        fi

        if [[ "$_sp_live_bar" == "1" && -n "$_sp_tty_fd" ]]; then
          exec 1>&"$_sp_tty_fd" 2>&"$_sp_tty_fd"
        fi

        if [[ "$_sp_trace" != "1" ]]; then
          if [[ "$timed_out" == "1" ]]; then
            printf '%s⚠ stackpanel hook timed out after %ss: %s %s%s\n' \
              "$_sp_c_red" "''${timed_out_s:-$_sp_step_timeout}" "$id" "$label" "$_sp_c_reset"
            printf '%s  Add `# stackpanel-timeout: 30` to the hook or set STACKPANEL_HOOK_TIMEOUT=30 to allow more time.%s\n' \
              "$_sp_c_dim" "$_sp_c_reset"
          fi
          return 0
        fi

        local end_ms elapsed fmt color sym suffix="" notable="0"
        end_ms="$(_sp_now_ms)"
        elapsed=$(( end_ms - _sp_step_start_ms ))
        if (( elapsed < 0 )); then
          elapsed=0
        fi
        _sp_trace_records+=("''${elapsed}"$'\t'"''${id}"$'\t'"''${label}"$'\t'"''${rc}"$'\t'"''${timed_out}"$'\t'"''${timed_out_s:-$_sp_step_timeout}")
        fmt="$(_sp_fmt_ms "$elapsed")"
        if [[ "$timed_out" == "1" ]]; then
          color="$_sp_c_err_bold"
          sym="⏱"
          suffix=" [TIMEOUT >''${timed_out_s:-$_sp_step_timeout}s — add \`# stackpanel-timeout: 30\` to opt in]"
          notable="1"
        elif (( rc != 0 )); then
          color="$_sp_c_err_bold"
          sym="✗"
          suffix=" [exit ''${rc}]"
          notable="1"
        elif (( elapsed >= _sp_trace_very_slow_ms )); then
          color="$_sp_c_red"
          sym="✓"
          suffix=" [SLOW]"
          notable="1"
        elif (( elapsed >= _sp_trace_slow_ms )); then
          color="$_sp_c_amber"
          sym="✓"
        else
          color="$_sp_c_dim"
          sym="✓"
        fi

        if [[ "$_sp_live_bar" == "1" ]]; then
          local has_out="0"
          if [[ -n "$_sp_hook_out" && -s "$_sp_hook_out" ]]; then
            has_out="1"
          fi
          if [[ "$has_out" == "1" || "$notable" == "1" ]]; then
            _sp_clear_bar
            if [[ "$has_out" == "1" ]]; then
              ${pkgs.coreutils}/bin/cat "$_sp_hook_out" >&"$_sp_tty_fd"
              if [[ -n "$(${pkgs.coreutils}/bin/tail -c 1 "$_sp_hook_out" 2>/dev/null || true)" ]]; then
                printf '\n' >&"$_sp_tty_fd"
              fi
            fi
            if [[ "$notable" == "1" ]]; then
              printf '%s%s %-10s %s (%s)%s%s\n' "$color" "$sym" "$id" "$label" "$fmt" "$suffix" "$_sp_c_reset" >&"$_sp_tty_fd"
            fi
          fi
          _sp_draw_bar "$_sp_step_idx" "$_sp_step_idx" "$color" "$sym" "$id" "''${label} (''${fmt})"
        else
          local bar
          bar="$(_sp_progress_bar "$_sp_step_idx" "$_sp_step_idx")"
          printf '%s %s%s %-10s %s (%s)%s%s\n' "$bar" "$color" "$sym" "$id" "$label" "$fmt" "$suffix" "$_sp_c_reset"
        fi
        return 0
      }

      _sp_trace_summary() {
        if [[ "$_sp_trace" != "1" ]]; then
          return 0
        fi
        local total_ms=$(( $(_sp_now_ms) - _sp_hook_start_ms ))
        if (( total_ms < 0 )); then
          total_ms=0
        fi
        local count="''${#_sp_trace_records[@]}"
        if [[ "$_sp_live_bar" == "1" && -n "$_sp_tty_fd" ]]; then
          local done_bar
          done_bar="$(_sp_progress_bar "$count" "$count")"
          printf '\r\033[2K%s %s✓ %d hooks completed (%s)%s\n' \
            "$done_bar" "$_sp_c_green" "$count" "$(_sp_fmt_ms "$total_ms")" "$_sp_c_reset" >&"$_sp_tty_fd"
          _sp_bar_visible="0"
        fi
        printf '\n%s── stackpanel shell hook trace (total: %s, %d hooks, default timeout: %ss) ──%s\n' \
          "$_sp_c_cyan" "$(_sp_fmt_ms "$total_ms")" "$count" "$_sp_default_timeout" "$_sp_c_reset"

        local shown=0 hidden=0
        local line ms id label rc timed_out timed_out_s fmt color tag
        while IFS=$'\t' read -r ms id label rc timed_out timed_out_s; do
          [[ -z "$ms" ]] && continue
          if (( shown >= 10 || (ms < 50 && rc == 0 && timed_out == 0 && shown >= 5) )); then
            hidden=$(( hidden + 1 ))
            continue
          fi
          fmt="$(_sp_fmt_ms "$ms")"
          tag=""
          if [[ "$timed_out" == "1" ]]; then
            color="$_sp_c_err_bold"
            tag=" [TIMEOUT >''${timed_out_s}s]"
          elif (( rc != 0 )); then
            color="$_sp_c_err_bold"
            tag=" [exit ''${rc}]"
          elif (( ms >= _sp_trace_very_slow_ms )); then
            color="$_sp_c_red"
            tag=" [SLOW]"
          elif (( ms >= _sp_trace_slow_ms )); then
            color="$_sp_c_amber"
          else
            color="$_sp_c_dim"
          fi
          printf '  %s%7s  %-10s %s%s%s\n' "$color" "$fmt" "$id" "$label" "$tag" "$_sp_c_reset"
          shown=$(( shown + 1 ))
        done < <(printf '%s\n' "''${_sp_trace_records[@]}" | ${pkgs.coreutils}/bin/sort -t $'\t' -k1,1nr)

        if (( hidden > 0 )); then
          printf '  %s(%d faster hooks omitted; STACKPANEL_TRACE=0 to silence, =2 for xtrace, STACKPANEL_HOOK_TIMEOUT=<s|0>)%s\n' \
            "$_sp_c_dim" "$hidden" "$_sp_c_reset"
        else
          printf '  %s(STACKPANEL_TRACE=0 to silence, =2 for xtrace, STACKPANEL_HOOK_TIMEOUT=<s|0>)%s\n' \
            "$_sp_c_dim" "$_sp_c_reset"
        fi
      }

      if [[ "$_sp_trace" == "1" ]]; then
        _sp_hook_start_ms="$(_sp_now_ms)"
      fi

      ${lib.concatStringsSep "\n" (
        lib.mapAttrsToList (k: v: "export ${k}=${lib.escapeShellArg (toString v)}") allEnv
      )}

      ${stackpanelHook}

      _sp_trace_summary
      if [[ -n "$_sp_tty_fd" ]]; then
        exec 1>&"$_sp_tty_fd" 2>&"$_sp_tty_fd"
        exec {_sp_tty_fd}>&-
      fi
      if [[ "$_sp_injected_clicolor" == "1" ]]; then
        unset CLICOLOR_FORCE
      fi
      if [[ "$_sp_injected_columns" == "1" ]]; then
        unset COLUMNS
      fi
      if [[ -n "$_sp_hook_out" ]]; then
        rm -f "$_sp_hook_out" 2>/dev/null || true
      fi
      if [[ -n "$_sp_wd_flag" ]]; then
        rm -f "$_sp_wd_flag" 2>/dev/null || true
      fi
      if (( _sp_had_monitor )); then
        set -m
      fi
      unset -f _sp_now_ms _sp_fmt_ms _sp_progress_bar _sp_clear_bar _sp_draw_bar _sp_trace_begin _sp_trace_end _sp_trace_summary
    }

    __stackpanel_shell_hook_main >&2
  '';

  shellHookFile = pkgs.writeTextFile {
    name = "stackpanel-shellhook";
    text = shellHookContent;
    executable = true;
    destination = "/shellhook.sh";
  };
in
pkgs.mkShellNoCC {
  name = "stackpanel-${spConfig.name or "dev"}";

  packages = shellPackages;
  nativeBuildInputs = devshellOutputs.nativeBuildInputs or [ ];
  buildInputs = devshellOutputs.buildInputs or [ ];

  STACKPANEL_SHELL_HOOK_PATH = "${shellHookFile}/shellhook.sh";

  shellHook = ''
    source "${shellHookFile}/shellhook.sh"

    if [[ -n "''${STACKPANEL_STATE_DIR:-}" ]]; then
      mkdir -p "$STACKPANEL_STATE_DIR"
      ln -sf "${shellHookFile}/shellhook.sh" "$STACKPANEL_STATE_DIR/shellhook.sh"
    fi
  '';

  passthru = {
    inherit (eval) stackpanelConfig;
    inherit stackpanelSerializable;
    stackpanelPackages = allSerializedPackages;
    devshellConfig = devshellOutputs;
    packages = allPackages;
    env = allEnv;
    processes = spConfig.process-compose.processes or { };
  };
}
