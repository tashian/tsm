import Foundation

/// Finds the command a shell was started to run with `-c`, and removes the
/// wrapper that agent harnesses put around it.
enum ShellCommand {
    static let shells: Set<String> = ["sh", "bash", "zsh", "fish", "dash", "ksh"]

    /// Long options that take the next argument as their value.
    private static let longValueOptions: Set<String> = ["--rcfile", "--init-file", "--emulate", "--init-command"]
    /// Letters in a short-option cluster that take the next argument: -o/-O
    /// (sh, bash, zsh, ksh) and -C (fish --init-command).
    private static let shortValueLetters: Set<Character> = ["o", "O", "C"]

    /// Statements Claude Code's Bash tool puts before `eval '<command>'`.
    /// Each must match one whole top-level statement. HOME stands for the
    /// user's home directory, so a snapshot or guard folder anywhere else
    /// does not count. The wrapper changes between Claude Code versions and
    /// platforms; a statement missing from this list is shown in the dialog,
    /// not dropped.
    private static let wrapperStatementPatterns: [String] = [
        #"source HOME/\.claude/shell-snapshots/snapshot-[A-Za-z0-9_-]+\.sh 2>/dev/null \|\| true"#,
        #"(?:\\builtin )?shopt -u extglob(?: failglob)? 2>/dev/null \|\| true"#,
        #"\{ \\builtin unalias -- '[A-Za-z0-9_]+'; \\builtin unset -f -- '[A-Za-z0-9_]+'; \} >/dev/null 2>&1 \|\| true"#,
        #"\\builtin export BUN_OPTIONS="--smol\$\{BUN_OPTIONS:\+ \$BUN_OPTIONS\}""#,
        // Puts Claude Code's rm guard folder first on PATH.
        #"\{ \{ \\builtin test -x HOME/\.claude/rm-guard/([0-9a-f]+)/refuse/rm && \\builtin test -x /bin/sh && \\builtin export PATH=HOME/\.claude/rm-guard/\1/refuse"\$\{PATH:\+:\$PATH\}" && \\builtin shopt -s checkhash; \} 2>/dev/null \|\| :; \}"#,
    ]
    /// Drops empty or relative LD_LIBRARY_PATH entries (Linux builds of
    /// Claude Code). Matched as exact text.
    static let wrapperLibraryPathStatement = ##"{ 'eval' 'case ":${LD_LIBRARY_PATH:-/}:" in *[:\;[:cntrl:]][!/]*) __cc_lib_rest="${LD_LIBRARY_PATH}:"; __cc_lib_kept=; __cc_lib_drop=; while :; do case "$__cc_lib_rest" in '"'"''"'"') break;; esac; __cc_lib_size=${#__cc_lib_rest}; __cc_lib_entry="${__cc_lib_rest%%[:;[:cntrl:]]*}"; __cc_lib_rest="${__cc_lib_rest#"$__cc_lib_entry"?}"; case $((${#__cc_lib_rest} < __cc_lib_size)) in 0*) __cc_lib_drop=1; break;; esac; case "$__cc_lib_entry" in /*|'"'"'$ORIGIN'"'"'|'"'"'$ORIGIN/'"'"'*|'"'"'${ORIGIN}'"'"'|'"'"'${ORIGIN}/'"'"'*) __cc_lib_kept="${__cc_lib_kept:+${__cc_lib_kept}:}$__cc_lib_entry";; *) __cc_lib_drop=1;; esac; done; case "$__cc_lib_drop" in '"'"''"'"') ;; *) ( LD_LIBRARY_PATH= ) 2>/dev/null && LD_LIBRARY_PATH="${__cc_lib_kept:-/dev/null/none}";; esac; unset -v __cc_lib_rest __cc_lib_kept __cc_lib_entry __cc_lib_size __cc_lib_drop;; esac' 2>/dev/null || :; }"##
    /// The wrapper's last statement, after `eval '<command>' < /dev/null`.
    private static let wrapperTrailer = try! NSRegularExpression(pattern: #"\Apwd -P >\| \S+\z"#)

    /// The home directory from the user database, not from $HOME, which the
    /// first client to start tsmd passes on to it.
    static let userHome: String = {
        if let pw = getpwuid(getuid()), let dir = pw.pointee.pw_dir { return String(cString: dir) }
        return NSHomeDirectory()
    }()

    private static func wrapperStatementRegexes(home: String) -> [NSRegularExpression] {
        let escapedHome = NSRegularExpression.escapedPattern(for: home)
        return wrapperStatementPatterns.map { pattern in
            let body = pattern.replacingOccurrences(of: "HOME", with: escapedHome)
            return try! NSRegularExpression(pattern: #"\A(?:"# + body + #")\z"#)
        }
    }

    static func command(fromShellArgv argv: [String], home: String = userHome) -> String? {
        script(fromShellArgv: argv).map { unwrapEval($0, home: home) }
    }

    /// The script argument of `<shell> [options] -c [options] <script>`, or
    /// nil if argv is not a shell started with -c.
    static func script(fromShellArgv argv: [String]) -> String? {
        guard let first = argv.first, shells.contains(shellName(first)) else { return nil }
        var sawC = false
        var i = 1
        while i < argv.count {
            let arg = argv[i]
            if arg == "--command", i + 1 < argv.count { return argv[i + 1] }
            if arg.hasPrefix("--command=") { return String(arg.dropFirst("--command=".count)) }
            if arg == "--" || arg == "-" {
                i += 1
                break
            }
            if arg.hasPrefix("--") {
                i += longValueOptions.contains(arg) ? 2 : 1
                continue
            }
            if (arg.hasPrefix("-") || arg.hasPrefix("+")) && arg.count > 1 {
                let letters = arg.dropFirst()
                if letters.contains("c") { sawC = true }
                i += 1 + letters.filter { shortValueLetters.contains($0) }.count
                continue
            }
            return sawC ? arg : nil
        }
        return sawC && i < argv.count ? argv[i] : nil
    }

    /// A shell with no script and no -c: a terminal tab, not a command.
    static func isInteractive(_ argv: [String]) -> Bool {
        guard let first = argv.first, shells.contains(shellName(first)) else { return false }
        return script(fromShellArgv: argv) == nil
            && argv.dropFirst().allSatisfy { $0.hasPrefix("-") || $0.hasPrefix("+") }
    }

    /// Returns the command inside Claude Code's Bash tool wrapper:
    /// `source <snapshot> && … && eval '<command>' < /dev/null && pwd -P >| <file>`.
    ///
    /// The script is split into its top-level `&&` statements. The last two
    /// must be `eval <one word> < /dev/null` and the `pwd -P` trailer;
    /// otherwise the script is returned unchanged. Statements before them
    /// that match a known wrapper statement are dropped. Any other statement
    /// stays, in order, in front of the command, so nothing outside the eval
    /// word can hide when Claude Code adds a statement this file lacks.
    static func unwrapEval(_ script: String, home: String = userHome) -> String {
        guard let statements = topLevelStatements(script), statements.count >= 2,
              matches(wrapperTrailer, statements[statements.count - 1]),
              let command = evalWord(statements[statements.count - 2]) else { return script }
        let known = wrapperStatementRegexes(home: home)
        let unknown = statements.dropLast(2).filter { statement in
            statement != wrapperLibraryPathStatement && !known.contains { matches($0, statement) }
        }
        return (unknown + [command]).joined(separator: " && ")
    }

    /// The command in `eval <word> < /dev/null`, quoting removed, or nil if
    /// the statement has any other shape (more words, other redirections).
    private static func evalWord(_ statement: String) -> String? {
        guard statement.hasPrefix("eval ") else { return nil }
        let chars = Array(statement.dropFirst("eval ".count).unicodeScalars)
        guard let (word, end) = shellWord(chars), end > 0,
              String(String.UnicodeScalarView(chars[end...])) == " < /dev/null" else { return nil }
        return word
    }

    /// Splits a script at each ` && ` outside quotes, braces, and
    /// parentheses. Returns nil when quotes or brackets do not balance, or
    /// when the script has a newline or a comment outside quotes: those end
    /// a statement where this split would not. Works on Unicode scalars, as
    /// the shell sees bytes: a combining mark must not hide a quote.
    static func topLevelStatements(_ script: String) -> [String]? {
        let chars = Array(script.unicodeScalars)
        var statements: [String] = []
        var current = String.UnicodeScalarView()
        var depth = 0
        var i = 0
        while i < chars.count {
            let c = chars[i]
            switch c {
            case "'":
                guard let close = chars[(i + 1)...].firstIndex(of: "'") else { return nil }
                current.append(contentsOf: chars[i...close])
                i = close + 1
                continue
            case "\"":
                var j = i + 1
                while j < chars.count, chars[j] != "\"" {
                    if chars[j] == "\\" { j += 1 }
                    j += 1
                }
                guard j < chars.count else { return nil }
                current.append(contentsOf: chars[i...j])
                i = j + 1
                continue
            case "\\":
                guard i + 1 < chars.count, chars[i + 1] != "\n", chars[i + 1] != "\r" else { return nil }
                current.append(contentsOf: chars[i...(i + 1)])
                i += 2
                continue
            case "\n", "\r":
                return nil
            case "#" where current.isEmpty || current.last == " " || current.last == "\t":
                return nil
            case "{", "(":
                depth += 1
            case "}", ")":
                depth -= 1
                if depth < 0 { return nil }
            case "&" where depth == 0 && current.last == " " && i + 2 < chars.count
                    && chars[i + 1] == "&" && chars[i + 2] == " ":
                current.removeLast()
                statements.append(String(current))
                current = String.UnicodeScalarView()
                i += 3
                continue
            default:
                break
            }
            current.append(c)
            i += 1
        }
        guard depth == 0 else { return nil }
        statements.append(String(current))
        return statements
    }

    /// Parses one POSIX shell word from the start of `chars`. Returns the
    /// word with quoting removed and the index where it ends, or nil if a
    /// quote does not close.
    private static func shellWord(_ chars: [Unicode.Scalar]) -> (String, Int)? {
        var out = String.UnicodeScalarView()
        var i = 0
        while i < chars.count {
            switch chars[i] {
            case "'":
                guard let close = chars[(i + 1)...].firstIndex(of: "'") else { return nil }
                out.append(contentsOf: chars[(i + 1)..<close])
                i = close + 1
            case "\"":
                var j = i + 1
                while j < chars.count, chars[j] != "\"" {
                    if chars[j] == "\\", j + 1 < chars.count, "\"\\$`".unicodeScalars.contains(chars[j + 1]) { j += 1 }
                    out.append(chars[j])
                    j += 1
                }
                guard j < chars.count else { return nil }
                i = j + 1
            case "\\":
                guard i + 1 < chars.count else { return nil }
                out.append(chars[i + 1])
                i += 2
            case " ", "\t", "\n", "\r", ";", "&", "|", "<", ">", "(", ")":
                return (String(out), i)
            default:
                out.append(chars[i])
                i += 1
            }
        }
        return (String(out), i)
    }

    private static func matches(_ re: NSRegularExpression, _ s: String) -> Bool {
        re.firstMatch(in: s, range: NSRange(s.startIndex..., in: s)) != nil
    }

    /// "/bin/bash" → "bash"; login shells start with "-": "-zsh" → "zsh".
    private static func shellName(_ argv0: String) -> String {
        var name = (argv0 as NSString).lastPathComponent
        if name.hasPrefix("-") { name.removeFirst() }
        return name
    }
}
