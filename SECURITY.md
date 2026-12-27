# Security

## Reporting

Please use **Report a vulnerability** on the repository's Security tab. It opens a
private conversation with the maintainer. Do not open a public issue. This is a small
project: expect an answer within about a week. Only the latest release is supported.

## What recoup is built to do

- **Read-only until `restore`.** `restore` creates files under a temporary name, never
  replaces an existing file without `--overwrite`, and then keeps the old one as
  `<name>.before-recoup`.
- **Offline.** No network access and no telemetry. git is called with
  every transport switched off.
- **Safe in a repository you do not trust.** A repository can configure programs for
  git to run. recoup only uses git commands and settings that do not start them:
  no filters, hooks, text converters, signature checks or file system monitors. It
  ignores bare repositories hidden inside another one.
- **Stays in the folder.** Writes do not follow links out of the folder, and
  nothing is ever written into `.git`.
- **Project content is not trusted.** Source maps and leftover copies come from the
  project's author. They never win over your editor's or agent's versions, and a
  folder restore leaves them out unless you say `--all` or `--to`.
  Commits also come from the project's authors, but count as normal versions: check the
  list before you restore in a repository you do not trust.
- **Quiet about secrets.** Lists do not show content. Files that usually hold secrets,
  such as `.env`, are created readable only by you on Linux and macOS.

## What it does not protect against

- Someone who can already write to your home folder can forge logs and histories.
- `show`, `diff`, `find` and `restore` output whatever the old version contained,
  including secrets.
- A `.env.before-recoup` copy may not be covered by your `.gitignore`.
