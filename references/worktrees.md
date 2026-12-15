# Worktrees

Read always, before making any Git worktree, in any repository and with any harness.

Every Git worktree made in a Walkie session goes in `~/.wwt/<repo>/<name>`. This rule wins over the default path of any other workflow you follow.

- `<repo>` is the folder name of the main repository, the project name the session pin shows. It is the same from a subfolder and from a linked worktree. Two repositories with the same folder name share `~/.wwt/<repo>`.
- `<name>` is the branch name, new or existing, with each `/` turned into `-`, so `feature/x` gives `feature-x`. A detached worktree uses `detached-<short commit hash>`.
- When that path exists, add `-2`, `-3` and so on, and take the first free path. Never delete, empty or reuse a folder that is already there.
- Make the worktree with `git worktree add <path>`. Never use a harness worktree tool that picks its own folder.
- A worktree is never inside the repository or beside its folder.
- Existing worktrees stay where they are. Nothing is moved.
