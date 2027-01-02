import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

/**
 * A scratch directory Alma owns, for children that need somewhere to write.
 *
 * The point is ownership: anything under here can be swept, and nothing under
 * here is the user's. It exists because a child process's droppings have to
 * land SOMEWHERE, and the two places they must never land are the user's home
 * directory and their workspace.
 */
export function almaScratchDir(): string {
    const base = process.env.ALMA_USER_DATA_DIR || path.join(os.homedir(), '.config', 'alma');
    const dir = path.join(base, 'scratch');
    try {
        fs.mkdirSync(dir, { recursive: true });
        return dir;
    } catch {
        return os.tmpdir();
    }
}

let runningCliDirectory: string | null | undefined;
export function getRunningCliDirectory(): string | null {
    if (runningCliDirectory !== undefined) return runningCliDirectory;
    runningCliDirectory = null;
    const here = path.dirname(fileURLToPath(import.meta.url));
    const devSource = path.basename(here) === 'bin' ? path.join(here, 'alma') : path.resolve(here, '..', '..', 'bin', 'alma');
    const resources = process.resourcesPath;
    const bundledSource = resources ? path.join(resources, 'cli', 'alma') : '';
    const bundledRuntime = resources ? path.join(resources, 'bun', process.platform === 'win32' ? 'bun.exe' : 'bun') : '';
    // A headless development bundle may stage the CLI without bundling Bun.
    const source = bundledSource && fs.existsSync(bundledSource) ? bundledSource : devSource;
    const useBun = source === bundledSource && fs.existsSync(bundledRuntime);
    if (!fs.existsSync(source)) return null;
    // The Windows package's executable preserves multiline arguments that
    // the batch wrapper truncates (GitHub: alma-releases#1171).
    if (useBun && process.platform === 'win32') {
        const directory = path.join(resources!, 'cli', 'bin');
        if (fs.existsSync(path.join(directory, 'alma.exe'))) {
            runningCliDirectory = directory;
            return directory;
        }
    }
    try {
        const directory = path.join(almaScratchDir(), `cli-${process.pid}`);
        fs.mkdirSync(directory, { recursive: true });
        const wrappers = runningCliWrappers(useBun ? bundledRuntime : process.execPath, source, !useBun);
        fs.writeFileSync(path.join(directory, 'alma'), wrappers.posix, { mode: 0o700 });
        if (process.platform === 'win32') fs.writeFileSync(path.join(directory, 'alma.cmd'), wrappers.windows);
        runningCliDirectory = directory;
    } catch (error) {
        console.warn('[Shell] Could not bind running Alma CLI:', error instanceof Error ? error.message : 'unknown error');
    }
    return runningCliDirectory;
}

export function shellQuote(value: string): string {
    return `'${value.split("'").join("'\\''")}'`;
}

/**
 * Windows path → the form Git Bash (MSYS) keeps in `$PATH`: `C:\a\b` becomes
 * `/c/a/b`, `\\srv\share\x` becomes `//srv/share/x`. A `C:/a/b` entry is NOT
 * usable there — bash splits `$PATH` on `:`, so the drive letter becomes its
 * own entry ("C") and the rest a path relative to the MSYS root; every child
 * then gets a broken PATH back.
 */
export function toMsysPath(windowsPath: string): string {
    const forward = windowsPath.split(path.win32.sep).join('/');
    const drive = forward.match(/^([A-Za-z]):\/(.*)$/);
    if (drive) return `/${drive[1].toLowerCase()}/${drive[2]}`;
    return forward;
}

/** Process-owned wrappers, never a rewrite of the user's installed CLI. */
export function runningCliWrappers(runtime: string, source: string, electronRuntime: boolean) {
    const cmdQuote = (value: string) => `"${value.split('%').join('%%')}"`;
    return {
        posix: `#!/bin/sh\nexec ${electronRuntime ? 'env ELECTRON_RUN_AS_NODE=1 ' : ''}${shellQuote(runtime)} ${shellQuote(source)} "$@"\n`,
        windows: `@echo off\r\nsetlocal\r\n${electronRuntime ? 'set "ELECTRON_RUN_AS_NODE=1"\r\n' : ''}${cmdQuote(runtime)} ${cmdQuote(source)} %*\r\n`,
    };
}

/** Login shell startup files may reset PATH; bind the CLI after they run. */
export function bindRunningCli(command: string, directory: string | null, shellType: 'bash' | 'powershell' | 'cmd'): string {
    if (!directory) return command;
    // getShellInfo currently never selects cmd; do not emit POSIX syntax for
    // legacy callers. Its inherited PATH still points at the owned .cmd wrapper.
    if (shellType === 'cmd') return command;
    if (shellType === 'powershell') return `$env:PATH = '${directory.split("'").join("''")};' + $env:PATH; ${command}`;
    const dir = process.platform === 'win32' ? toMsysPath(directory) : directory;
    return `export PATH=${shellQuote(dir)}:"$PATH"; ${command}`;
}
