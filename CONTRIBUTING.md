# Contributing to VEQRI

## Making a change

You need Go in the version that `go.mod` names, and nothing else for the core.

1. Read [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md). [AGENTS.md](AGENTS.md) has the
   rules for code and texts in short form.
2. Open an issue first when the change is large, adds a dependency, or changes the
   protocol, what agents may do, or who can reach the core.
3. Run `make check`, and `make race` when goroutines changed. On macOS the race
   detector needs the Xcode command line tools.

A new capability is a package with a `core.Module` and one line in
`cmd/veqri/modules.go`.

Tests, examples and commit messages use invented names, paths and events. Never include
tokens, logs with private data, or anything else from a real `~/.veqri`.

## License

VEQRI is free and open-source software licensed under the GNU Affero General Public License v3.0 (AGPLv3). You may use, study, modify, and redistribute it subject to that license.

If you distribute a modified version, or make a modified version available for use over a network, AGPLv3 requires you to provide its complete corresponding source code under the same license.

## Contribution terms

By submitting a pull request, patch, issue attachment, or other contribution, you confirm that:

1. You have read and agree to the repository LICENSE.
2. Your contribution is your original work, or you have all rights and permissions needed to submit it.
3. Your contribution contains no secrets, confidential material, or third-party code or data that cannot be licensed under AGPLv3.
4. You license your contribution under AGPLv3, so it can be included in VEQRI and redistributed by anyone under AGPLv3.
5. You retain copyright in your contribution. Submission does not guarantee that it will be merged.

If you submit on behalf of an employer or another legal entity, you confirm that you are authorized to accept these terms for that entity.

## Pull requests

- Keep each PR focused. Say what it changes and why, and how you checked it.
- Complete the checklist in the pull request template.
- Maintainers may close or reject any PR at their discretion.
