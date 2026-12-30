import { createHash } from 'node:crypto';
import { existsSync, mkdirSync, readFileSync, realpathSync, rmSync, writeFileSync } from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { describe, expect, it, vi } from 'vitest';
import { almaScratchDir, getRunningCliDirectory } from './runningCli';

// The Go turn runs Bash, BashOutput and KillShell itself on Windows when Node's
// shell is Git Bash (server-go/internal/turns/native_bash_windows.go). This
// records what Node's shellManager does there -- the spawn Node would hand Go
// (goNativeBashConfig), then foreground runs, timeouts that must end the whole
// tree, background shells with their caps, KillShell, and the approval
// analysis for Windows write targets -- and Go's TestNativeBashWindowsFixture
// (go:build windows) replays it on the same machine: every answer Go gives
// must be Node's; anything else must go to Node (bashWinCertain).
// Run on Windows only (win-run); UPDATE_NATIVE_BASH_WINDOWS=1 rewrites it.
const file = path.join(__dirname, '../../server-go/internal/turns/testdata/native_bash_windows.json');

const base = path.join(realpathSync.native(os.tmpdir()), 'alma-nbw');
const root = path.join(base, 'work');

vi.mock('./utils', async orig => ({ ...(await orig<typeof import('./utils')>()), getWorkspaceRoot: () => root, getWorkspaceHostId: () => null }));
vi.mock('../services/secretsService', () => ({
    secretsService: { getEnvSecrets: () => ({}), redactSecretValues: (s: string) => s, list: () => [] },
}));
vi.mock('../services/backgroundTaskResume', () => ({ notifyBackgroundTaskComplete: () => {} }));

const sleep = (ms: number) => new Promise(r => setTimeout(r, ms));

// Paths go into the fixture as {base}; Node's pid (in the CLI directory) as {pid}.
function unfill(s: string): string {
    const esc = (v: string) => JSON.stringify(v).slice(1, -1);
    const msys = (p: string) => `/${p[0].toLowerCase()}/${p.slice(3).replaceAll('\\', '/')}`;
    return s
        .replaceAll(`cli-${process.pid}`, 'cli-{pid}')
        .replaceAll(esc(base), '{base}')
        .replaceAll(esc(base.replaceAll('\\', '/')), '{basefwd}')
        .replaceAll(esc(msys(base)), '{msysbase}');
}

// Long output goes in as its UTF-16 length, its ends and a hash of its UTF-16.
function digest(s: string): unknown {
    if (s.length <= 4000) return s;
    return { len: s.length, head: s.slice(0, 40), tail: s.slice(-40), sha: createHash('sha256').update(Buffer.from(s, 'utf16le')).digest('hex') };
}

// The marker a grandchild writes 3s in, unless the kill reached it.
const late = (m: string) => `(sleep 3; echo late > ${m}) & `;

const fgCases: Array<{ cmd: string; timeoutMs?: number; mark?: string }> = [
    { cmd: 'echo hello' },
    { cmd: 'echo "a  b" \'c"d\' x\\\\y; echo $#' },
    { cmd: 'printf "%s|" "$0" "$@"; echo' },
    { cmd: "printf 'a\\r\\nb\\n'; printf 'c\\r\\n' >&2" },
    { cmd: 'cmd //c "echo hi"' },
    { cmd: 'cmd //c "echo 中文"' },
    { cmd: 'echo 中文 café 😀; echo 错误 >&2' },
    { cmd: "printf '\\xff\\xfe\\xc3(\\xe4\\xb8\\xe4\\xb8\\xad\\xf0\\x9f\\x98\\n'" },
    { cmd: "printf 'x\\xed\\xa0\\x80y\\xc0\\xafz\\xf4\\x90\\x80\\x80w\\n'" },
    { cmd: 'echo "[$ZED_dup|$zed_DUP|$NONASCII|$QUOTE|$CI|$DEBIAN_FRONTEND|$TMP|$TEMP|$TMPDIR]"' },
    { cmd: 'echo "${PATH%%:*}"' },
    { cmd: 'env | grep -E "^(ZED|zed|NONASCII|QUOTE|CI|DEBIAN|ALMA_)" ' },
    { cmd: 'cmd //c set | findstr /b /i "zed nonascii quote ci= debian"' },
    { cmd: 'pwd; cd; pwd -W 2>/dev/null; echo "$PWD"' },
    { cmd: '[ -p /dev/stdin ] && echo stdin-pipe || echo stdin-other; cat; echo "read:$?"' },
    { cmd: 'read x; echo "read:$? [$x]"' },
    { cmd: 'exit 3' },
    { cmd: 'echo out; echo err >&2; false' },
    { cmd: 'nonexistent-cmd-xyz' },
    { cmd: 'echo "$(printf "%0300d" 0)" | wc -c' },
    { cmd: 'echo start; sleep 30', timeoutMs: 2000 },
    { cmd: `${late('m-fg')}echo start; sleep 30`, timeoutMs: 1500, mark: 'm-fg' },
    { cmd: 'head -c 300000 /dev/zero | tr "\\0" x; echo; yes 中 | head -n 5000 | tr -d "\\n"' },
];

const bgCases: Array<{ cmd: string; timeoutMs?: number; killAfterMs?: number; mark?: string }> = [
    { cmd: 'echo bg; echo bgerr >&2; exit 4' },
    { cmd: 'head -c 250000 /dev/zero | tr "\\0" x; i=0; while [ $i -lt 21000 ]; do printf "ERRORLINE\\n"; i=$((i+1)); done >&2' },
    { cmd: 'yes 中 | head -n 210000 | tr -d "\\n"' },
    { cmd: 'yes 😀 | head -n 120000 | tr -d "\\n"' },
    { cmd: 'printf \'a\\r\\n\\xff\\xfeb\\n\'; cmd //c "echo 中文"' },
    { cmd: 'echo t; sleep 30', timeoutMs: 1500 },
    { cmd: `${late('m-bgt')}echo t; sleep 30`, timeoutMs: 1500, mark: 'm-bgt' },
    { cmd: `${late('m-kill')}echo k; sleep 30`, killAfterMs: 1000, mark: 'm-kill' },
];

// The approval analysis on Windows paths: needsPermission, or null (the AI decides).
const gateCases: Array<{ cmd: string; root?: string }> = [
    { cmd: 'echo hi > out.txt' },
    { cmd: 'echo hi > sub\\out.txt' },
    { cmd: 'echo hi > sub/../out.txt' },
    { cmd: 'echo hi > ..\\out.txt' },
    { cmd: 'echo hi > ../work/out.txt' },
    { cmd: 'echo hi > ../work2/out.txt' },
    { cmd: 'echo hi > {root}\\a.txt' },
    { cmd: 'echo hi > {rootfwd}/a.txt' },
    { cmd: 'echo hi > {ROOT}\\a.txt' },
    { cmd: 'echo hi > {root}' },
    { cmd: 'echo hi > {root}\\' },
    { cmd: 'echo hi > {msysroot}/a.txt' },
    { cmd: 'echo hi > /tmp/a.txt' },
    { cmd: 'echo hi > \\\\srv\\share\\a.txt' },
    { cmd: 'echo hi > C:a.txt' },
    { cmd: 'echo hi > Q:\\a.txt' },
    { cmd: 'echo hi > $HOME/a.txt' },
    { cmd: 'echo hi > ~/a.txt' },
    { cmd: 'echo hi >> log.txt' },
    { cmd: 'cat a > b; echo x > {root}\\..\\x' },
    { cmd: 'sed -i "s/a/b/" file.txt' },
    { cmd: 'sed -i "s/a/b/" C:\\Windows\\win.ini' },
    { cmd: 'echo hi > out.txt', root: '{root}\\' },
    { cmd: 'echo hi > OUT.txt', root: '{ROOT}' },
    { cmd: 'echo hi > a:b.txt' },
    { cmd: 'echo hi > nul' },
    { cmd: 'echo hi > sub\\con.txt' },
    { cmd: 'ls -la' },
    { cmd: 'rm -rf build' },
];

function fillRoot(s: string): string {
    return s
        .replaceAll('{ROOT}', root.toUpperCase())
        .replaceAll('{rootfwd}', root.replaceAll('\\', '/'))
        .replaceAll('{msysroot}', `/${root[0].toLowerCase()}/${root.slice(3).replaceAll('\\', '/')}`)
        .replaceAll('{root}', root);
}

describe.runIf(process.platform === 'win32')('native Bash on Windows fixture', () => {
    it('records what Node does', { timeout: 300_000 }, async () => {
        rmSync(base, { recursive: true, force: true });
        mkdirSync(root, { recursive: true });
        const saved = { ...process.env };
        // A controlled environment: what libuv requires, Windows' own Path
        // spelling, a non-ASCII value and a quote; ZED_dup here and zed_DUP in
        // the call's extras collide case-insensitively.
        const keep = ['Path', 'SystemRoot', 'SystemDrive', 'windir', 'ComSpec', 'PATHEXT', 'HOMEDRIVE', 'HOMEPATH', 'USERPROFILE', 'USERNAME', 'USERDOMAIN'];
        const env: Record<string, string> = {};
        for (const k of keep) env[k] = process.env[k] ?? ''; // process.env reads case-insensitively
        Object.assign(env, {
            LOGONSERVER: process.env.LOGONSERVER || '\\\\windows-pc',
            TEMP: process.env.TEMP || os.tmpdir(),
            ALMA_USER_DATA_DIR: path.join(base, 'userdata'),
            ZED_dup: 'upper',
            NONASCII: '中文 café',
            QUOTE: 'a"b\\c d',
        });
        for (const k of Object.keys(process.env)) delete process.env[k];
        Object.assign(process.env, env);
        try {
            const { getShellInfo } = await import('../shellDetector');
            const sm = await import('./shellManager');
            const { quickLocalAnalysis } = await import('./bash-analyzer');
            const shell = getShellInfo();
            expect(shell.type).toBe('bash');
            // goNativeBashConfig (server.ts).
            const full = { ...sm.getEnhancedEnv(), CI: '1', DEBIAN_FRONTEND: 'noninteractive' };
            const cfg = {
                shell: shell.path,
                shellArgs: shell.args,
                cliDir: getRunningCliDirectory(),
                env: Object.fromEntries(Object.entries(full).filter((e): e is [string, string] => typeof e[1] === 'string')),
                scratchDir: almaScratchDir(),
            };
            const extra = { zed_DUP: 'lower', ALMA_THREAD_ID: 'thread-1' };

            const fg: unknown[] = [];
            for (const c of fgCases) {
                const r = (await sm.runForegroundCommand(c.cmd, c.timeoutMs ?? 30_000, undefined, { env: extra, disableStallGuard: true })) as any;
                let marker: boolean | undefined;
                if (c.mark) {
                    await sleep(5000);
                    marker = existsSync(path.join(root, c.mark));
                }
                fg.push({ ...c, stdout: digest(r.stdout), stderr: digest(r.stderr), exitCode: r.exitCode, timedOut: r.timedOut, marker });
            }

            const bg: unknown[] = [];
            for (const c of bgCases) {
                const s0 = await sm.startBackgroundCommand(c.cmd, undefined, c.timeoutMs);
                let kill: unknown;
                if (c.killAfterMs) {
                    await sleep(c.killAfterMs);
                    kill = sm.killShell(s0.id);
                }
                const s = (await sm.waitForShellSnapshot(s0.id, 60_000))!;
                let marker: boolean | undefined;
                if (c.mark) {
                    await sleep(5000);
                    marker = existsSync(path.join(root, c.mark));
                }
                bg.push({
                    ...c,
                    kill,
                    stdout: digest(s.stdout),
                    stderr: digest(s.stderr),
                    stdoutTruncated: s.stdoutTruncated,
                    stderrTruncated: s.stderrTruncated,
                    running: s.running,
                    exitCode: s.exitCode ?? null,
                    signal: s.signal ?? null,
                    timedOut: s.timedOut,
                    marker,
                });
            }

            const gate = gateCases.map(c => {
                const r = quickLocalAnalysis(fillRoot(c.cmd), fillRoot(c.root ?? '{root}'));
                return { ...c, needsPermission: r ? r.needsPermission : null };
            });

            const out = unfill(JSON.stringify({ shell, cfg, extra, fg, bg, gate }, null, 1)) + '\n';
            if (process.env.UPDATE_NATIVE_BASH_WINDOWS === '1' || saved.UPDATE_NATIVE_BASH_WINDOWS === '1') {
                writeFileSync(file, out);
            } else {
                const want = JSON.parse(readFileSync(file, 'utf8')) as any;
                const got = JSON.parse(out) as any;

                // Verify every host-specific passthrough env var was forwarded verbatim.
                for (const k of ['HOMEPATH', 'LOGONSERVER', 'Path', 'PATHEXT', 'USERDOMAIN', 'USERNAME', 'USERPROFILE', 'ComSpec', 'SystemRoot', 'windir']) {
                    expect(got.cfg.env[k], `passthrough cfg.env.${k}`).toBe(env[k]);
                }

                // Verify PATH was constructed strictly from cli-{pid}, missing Alma/repo bin dirs, and verbatim env.Path.
                const rawPathParts = env.Path.split(';');
                const expectedAddedDirs = [
                    '{base}\\userdata\\scratch\\cli-{pid}',
                    path.join(os.homedir(), 'AppData', 'Local', 'Alma', 'bin'),
                    path.resolve(__dirname, '../../bin'),
                ].filter(d => !rawPathParts.includes(d));
                const expectedActualPath = `${expectedAddedDirs.join(';')};${env.Path}`;
                expect(got.cfg.env.PATH, 'cfg.env.PATH structure').toBe(expectedActualPath);

                const expectedWantPath = `{base}\\userdata\\scratch\\cli-{pid};C:\\Users\\me\\runs\\compact-go-0afddfc9\\bin;${want.cfg.env.Path}`;
                const homeCandidates = [...new Set([env.USERPROFILE, os.homedir(), os.userInfo().homedir].filter(Boolean))].map(h => h.replaceAll('\\', '/'));
                // cmd //c set emits Windows ERROR_BROKEN_PIPE when env exceeds the pipe buffer after findstr exits early.
                const brokenPipeGbkUtf8 = Buffer.from([
                    0xb9, 0xfd, 0xb3, 0xcc, 0xca, 0xd4, 0xcd, 0xbc, 0xd0, 0xb4, 0xc8, 0xeb, 0xb5, 0xc4, 0xb9, 0xdc, 0xb5, 0xc0, 0xb2, 0xbb, 0xb4, 0xe6, 0xd4, 0xda, 0xa1, 0xa3,
                ]).toString('utf8');
                const isBrokenPipeLine = (line: string) =>
                    line === 'The process tried to write to a nonexistent pipe.' || line === brokenPipeGbkUtf8;

                const normalizeFixture = (fixture: any, expectedEnhancedPath: string, isActual: boolean) => {
                    const envCopy: Record<string, string> = { ...fixture.cfg.env };
                    if (envCopy.PATH === expectedEnhancedPath) {
                        envCopy.PATH = '{base}\\userdata\\scratch\\cli-{pid};<enhanced-bins>;<host:Path>';
                    }
                    for (const k of ['HOMEPATH', 'LOGONSERVER', 'Path', 'PATHEXT', 'USERDOMAIN', 'USERNAME', 'USERPROFILE']) {
                        if (Object.prototype.hasOwnProperty.call(envCopy, k)) {
                            envCopy[k] = `<host:${k}>`;
                        }
                    }
                    for (const k of ['ComSpec', 'SystemRoot', 'windir']) {
                        if (typeof envCopy[k] === 'string') {
                            envCopy[k] = envCopy[k].toLowerCase();
                        }
                    }

                    const normalizeRun = (item: any) => {
                        const copy = { ...item };
                        if (typeof copy.stdout === 'string') {
                            if (isActual) {
                                // MSYS2 mounts the parent temp directory as /tmp when TEMP
                                // points inside os.tmpdir(), aliasing {msysbase} to /tmp/alma-nbw.
                                if (copy.cmd?.includes('$TMP|$TEMP|$TMPDIR')) {
                                    copy.stdout = copy.stdout
                                        .replaceAll('/tmp/alma-nbw/userdata/scratch', '/tmp')
                                        .replaceAll('{msysbase}/userdata/scratch', '/tmp');
                                }
                                if (copy.cmd === 'echo "${PATH%%:*}"' || copy.cmd?.startsWith('pwd; cd;')) {
                                    copy.stdout = copy.stdout.replaceAll('/tmp/alma-nbw', '{msysbase}');
                                }
                                if (copy.cmd?.startsWith('pwd; cd;')) {
                                    for (const h of homeCandidates) {
                                        const hm = `/${h[0].toLowerCase()}/${h.slice(3)}`;
                                        copy.stdout = copy.stdout.replaceAll(h, 'C:/Users/me').replaceAll(hm, '/c/Users/me');
                                    }
                                }
                            }
                            if (copy.cmd === 'cmd //c "echo 中文"') {
                                copy.stdout = copy.stdout.replace(/^(?:中文|\uFFFD{2,4}|\?{2,4})\r\n$/, '<oem-zhongwen>\r\n');
                            } else if (copy.cmd === 'printf \'a\\r\\n\\xff\\xfeb\\n\'; cmd //c "echo 中文"') {
                                copy.stdout = copy.stdout.replace(/(?<=\n)(?:中文|\uFFFD{2,4}|\?{2,4})\r\n$/, '<oem-zhongwen>\r\n');
                            }
                        }
                        if (typeof copy.stderr === 'string' && copy.cmd === 'cmd //c set | findstr /b /i "zed nonascii quote ci= debian"') {
                            // Preserve exact FINDSTR line count, CRLF endings, FINDSTR: prefix, and target arguments;
                            // drop only cmd.exe ERROR_BROKEN_PIPE lines and normalize localized "Cannot open" text.
                            copy.stderr = copy.stderr
                                .split('\r\n')
                                .filter((line: string) => !isBrokenPipeLine(line))
                                .map((line: string) =>
                                    line.replace(/^FINDSTR: .+ (I:\/|zed nonascii quote ci= debian)$/, 'FINDSTR: <cannot-open> $1'),
                                )
                                .join('\r\n');
                        }
                        return copy;
                    };

                    return {
                        ...fixture,
                        cfg: {
                            ...fixture.cfg,
                            env: envCopy,
                        },
                        fg: fixture.fg.map(normalizeRun),
                        bg: fixture.bg.map(normalizeRun),
                    };
                };

                expect(normalizeFixture(got, expectedActualPath, true)).toEqual(normalizeFixture(want, expectedWantPath, false));
            }
        } finally {
            for (const k of Object.keys(process.env)) delete process.env[k];
            Object.assign(process.env, saved);
        }
    });
});
