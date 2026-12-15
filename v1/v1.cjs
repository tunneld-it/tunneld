#!/usr/bin/env node
// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Launcher for the tunneld npm package.
//
// The Go binary is the whole program; this file finds the build for the host
// and hands it the process. Two places to look, in order:
//
//   1. A platform package, @tunneld-it/tunneld-<platform>-<arch>: one per
//      platform, each holding a single binary and declaring os/cpu so npm
//      installs only the one that matches the host. They are listed as
//      optionalDependencies of this package, pinned to the same version.
//   2. dist/tunneld-<platform>-<arch> beside this package: what `make
//      binaries` writes, so a checkout runs with `npx .`, and what a package
//      that ships every binary in dist/ carries.
//
// The key is process.platform + "-" + process.arch, which is also how the
// Makefile names its targets; win32 adds .exe. An x64 Node under Rosetta 2
// reports x64 and gets the darwin-x64 binary, which is fine: the Go build has
// no AVX requirement, so it runs translated.
//
// The binary is spawned asynchronously rather than with spawnSync so that this
// process outlives a Ctrl-C: the terminal delivers SIGINT to both, the tunnel
// tears down, and only then does the prompt come back carrying the binary's
// exit status. A signal aimed at this process alone (kill, a supervisor's
// SIGTERM) is forwarded, so the tunnel never outlives its launcher. The
// duplicate a Ctrl-C produces is harmless: tunneld's signal context swallows
// repeats until it exits.
//
// Beyond that, the launcher refuses a command line that could mean two
// things (misread, below), before the run starts, and names the quoting for
// each.
//
// -d, -l and -k are the binary's own flags, so they reach it as typed, and a
// brew user and an npx user never mean different things by the same flag.

const { spawn } = require("child_process");
const fs = require("fs");
const { constants } = require("os");
const path = require("path");

const PACKAGE_PREFIX = "@tunneld-it/tunneld";
const BINARY_NAME = "tunneld";
const WRAPPER_NAME = require("../package.json").name;

// Keep in step with PLATFORMS in the Makefile.
const PLATFORMS = [
  "darwin-arm64",
  "darwin-x64",
  "linux-arm64",
  "linux-x64",
  "win32-arm64",
  "win32-x64",
];

// How long -k waits for a run it has signalled to finish tearing down, and
// how often it looks.


// The status the binary exits with when another run holds this one's
// lock. Keep in step with RunningCode in v1/v1.go.
const RUNNING = 75;


function fail(message) {
  console.error(`${WRAPPER_NAME}: ${message}`);
  process.exit(1);
}

function binaryPath() {
  const key = `${process.platform}-${process.arch}`;
  if (!PLATFORMS.includes(key)) {
    fail(
      `unsupported platform ${process.platform} ${process.arch}; supported: ${PLATFORMS.join(", ")}`,
    );
  }
  const exe = process.platform === "win32" ? ".exe" : "";
  const pkg = `${PACKAGE_PREFIX}-${key}`;

  try {
    const dir = path.dirname(require.resolve(`${pkg}/package.json`));
    return path.join(dir, `${BINARY_NAME}${exe}`);
  } catch {
    // Not installed: --omit=optional, a lockfile written on another platform,
    // or a checkout. Fall through to the local build.
  }

  const local = path.join(__dirname, "..", "dist", `${BINARY_NAME}-${key}${exe}`);
  if (fs.existsSync(local)) {
    return local;
  }

  fail(
    `no binary for ${key}: ${pkg} is not installed and ${local} does not exist.\n` +
      "  Reinstall without --omit=optional. In a checkout, npm run dev -- <args> builds it and runs,\n" +
      "  or make host builds it for npx .",
  );
}

// isOrigin mirrors the Go parser's: a word that can only be an origin, a bare
// port (":3000") or a URL with a scheme. It is what ends a program's
// arguments.
function isOrigin(word) {
  if (word.startsWith(":")) {
    return /^:\d+$/.test(word);
  }
  return word.includes("://");
}

// onPath reports whether a word names a program on $PATH, the way the Go
// parser decides a bare word is a program: $PATH and the executable bit on
// Unix, PATHEXT on Windows. A relative $PATH entry (an empty one is the
// working directory) is skipped, as Go's exec.LookPath refuses what it finds
// there.
function onPath(word) {
  if (!word || word.includes("/") || word.includes(path.sep)) {
    return false;
  }
  const win = process.platform === "win32";
  let exts = [""];
  if (win) {
    exts = (process.env.PATHEXT || ".COM;.EXE;.BAT;.CMD").split(";").filter(Boolean);
    if (exts.some((ext) => word.toLowerCase().endsWith(ext.toLowerCase()))) {
      exts = [""];
    }
  }
  for (const dir of (process.env.PATH || "").split(path.delimiter)) {
    if (!path.isAbsolute(dir)) {
      continue;
    }
    for (const ext of exts) {
      try {
        const st = fs.statSync(path.join(dir, word + ext));
        if (st.isFile() && (win || st.mode & 0o111)) {
          return true;
        }
      } catch {
        // Not here; the next directory may have it.
      }
    }
  }
  return false;
}

// quote spells a word so that pasting it back into a shell gives the same
// word: as it is when nothing in it is special, single-quoted otherwise, or
// double-quoted for cmd.exe.
function quote(word) {
  if (/^[\w@%+=:,./-]+$/.test(word)) {
    return word;
  }
  if (process.platform === "win32") {
    return `"${word.replace(/"/g, '\\"')}"`;
  }
  return `'${word.replace(/'/g, "'\\''")}'`;
}

// misread looks for the command line that could mean two things:
//
//   npx tunneld claude "next dev"
//
// A bare program is greedy: it takes every word after it up to one that can
// only be an origin, so as written that is one program, claude, with "next
// dev" as its argument. Whoever typed it more likely meant two, and quoted
// "next dev" because a quoted group is complete. The quotes are gone before
// anything here runs, but what they left is visible: a word with whitespace
// inside it, whose first word is itself a program. That word, in a bare
// program's arguments and not the value of a flag before it (`sh -c "npm run
// dev"` is one program on purpose), is the case.
//
// The launcher refuses such a line rather than guessing, since a guess either
// way starts somebody a program they did not ask for, in public. It returns
// null, or the two lines that each say one thing: `two`, the bare program
// moved last so the quoted word is an origin of its own, and `one`, the
// program quoted together with its arguments, which is a word with
// whitespace in it and so never a bare program. Neither is itself misread,
// so whichever gets pasted back runs. A prompt (`claude "fix the bug"`) is
// not refused, because fix is not a program.
//
// Words starting with - before the first origin are the binary's flags and
// are skipped; the value of one given as a separate word is looked at like
// any other, which only matters if it names a program.
function misread(words) {
  const found = locate(words);
  if (!found) {
    return null;
  }
  const { first, i, j, end } = found;
  const word = words[i];
  const arg = words[j];

  // Each reading goes where the program stood. If what comes before it is a
  // run of the same program — `bash bash "next dev"` — that run would swallow
  // the reading in turn, so there it goes ahead of every origin instead: a
  // quoted group is complete, so nothing it precedes is affected. Only there,
  // since this cannot tell `--log-level debug`'s value from an origin, and
  // moving ahead of one would split a flag.
  const place = (reading, rest) => {
    const here = [...words.slice(0, i), ...reading, ...words.slice(end), ...rest];
    if (locate(here) === null) {
      return here;
    }
    return [...words.slice(0, first), ...reading, ...words.slice(first, i), ...words.slice(end), ...rest];
  };
  return {
    program: word,
    arg,
    two: place([arg], [word, ...words.slice(i + 1, j), ...words.slice(j + 1, end)]),
    one: place([group(words.slice(i, end))], []),
  };
}

// locate finds what misread describes: the first positional word, the bare
// program at i, the argument at j that could be an origin, and the end of the
// program's run. Null when there is none.
function locate(words) {
  let first = 0;
  while (first < words.length && words[first].startsWith("-")) {
    first++;
  }
  for (let i = first; i < words.length; i++) {
    const word = words[i];
    if (isOrigin(word) || /\s/.test(word) || !onPath(word)) {
      continue;
    }
    let end = i + 1;
    while (end < words.length && !isOrigin(words[end]) && words[end] !== word) {
      end++;
    }
    for (let j = i + 1; j < end; j++) {
      const arg = words[j];
      if (!/\s/.test(arg) || words[j - 1].startsWith("-")) {
        continue;
      }
      if (onPath(arg.trim().split(/\s+/)[0])) {
        return { first, i, j, end };
      }
    }
    i = end - 1;
  }
  return null;
}

// group spells a program and its arguments as the one word the Go parser
// splits back into them: each word with anything special in it quoted with
// the quote quote() will not wrap the whole in, so the two nest.
function group(words) {
  return words
    .map((w) => {
      if (/^[\w@%+=:,./-]+$/.test(w)) {
        return w;
      }
      if (process.platform === "win32") {
        return `'${w}'`;
      }
      return `"${w.replace(/["\\$`]/g, "\\$&")}"`;
    })
    .join(" ");
}

// ambiguous is the refusal for a line misread found: both readings, each
// ready to paste back.
function ambiguous(reading, prefix) {
  const line = (words) => [prefix, ...words.map(quote)].join(" ");
  const two = line(reading.two);
  const one = line(reading.one);
  const width = Math.max(two.length, one.length);
  return (
    `ambiguous: ${quote(reading.arg)} could be ${reading.program}'s argument or an origin of its own.\n` +
    `  Say which with quotes:\n` +
    `    ${two.padEnd(width)}  two origins\n` +
    `    ${one.padEnd(width)}  one origin`
  );
}

function signum(signal) {
  return 128 + (constants.signals[signal] ?? 0);
}

// start runs the binary on this process's own streams and waits for it,
// passing on its exit status. Listening keeps this process alive until the
// child is done. On POSIX a signal is also forwarded, for the case where only
// this pid was targeted. On Windows the console has already delivered Ctrl-C
// to the child, and child.kill() there is TerminateProcess, which would cut
// teardown short, so it only waits. -d is the binary's: it starts the run
// again in the background itself and exits once it is up, so this does too.
function start(bin, args) {
  const signals = ["SIGINT", "SIGTERM", "SIGHUP"];
  let child = null;

  // Leaves by letting the event loop run dry rather than process.exit, which
  // can cut short a write to a pipe that is still draining.
  const finish = (status) => {
    for (const signal of signals) {
      process.removeAllListeners(signal);
    }
    process.exitCode = status;
  };

  for (const signal of signals) {
    process.on(signal, () => {
      if (process.platform !== "win32") {
        child.kill(signal);
      }
    });
  }

  child = spawn(bin, args, { stdio: "inherit" });
  child.on("error", (err) => fail(`cannot run ${bin}: ${err.message}`));
  child.on("close", (code, signal) => {
    if (code === RUNNING) {
      console.error(
        `${WRAPPER_NAME}: it is running in the background or another terminal: npx ${WRAPPER_NAME} -k ends it`,
      );
    }
    // Node ignores some signals itself (SIGPIPE), so re-raising is
    // unreliable; report a signal death the way a shell does, 128+signum.
    finish(signal ? signum(signal) : (code ?? 1));
  });
}

function main() {
  const argv = process.argv.slice(2);
  const reading = misread(argv);
  if (reading) {
    fail(ambiguous(reading, `npx ${WRAPPER_NAME}`));
  }

  start(binaryPath(), argv);
}

if (require.main === module) {
  main();
}

module.exports = { ambiguous, isOrigin, misread, onPath, quote };
