# Contributing to walkie

Thanks for taking a look.

Pull requests are not accepted yet. walkie is built in a private repo, and each release is
copied here. A change merged here would be lost at the next release. Please open an issue
for a bug or an idea instead. This will change, and this file will say so.

## Build from source

walkie is written in Go. The code lives in `meow/`. You need Go at the version in
`meow/go.mod` or newer. The full gate also needs Bun, Node, git and jq.

To build a release archive for this machine, from the top of the repo:

```sh
release/build.sh
```

Run the Go tests from the top of the repo:

```sh
sh release/test.sh
```

It splits the slow `internal/app` tests over a few processes. Add `--race` to turn on the race
detector. It runs the tests in a clean environment, which matters: some tests fail when they
pick up variables from a running agent session. `TMPDIR=/tmp` keeps test socket paths short
enough for macOS.

To run every check CI runs, from the top of the repo:

```sh
sh release/gate.test.sh
release/gate.sh
```

## License

walkie is released under the GNU General Public License, version 3, in `LICENSE`.
