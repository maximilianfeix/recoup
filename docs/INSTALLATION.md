# Installation

recoup is one file without dependencies. For the git results, git must be installed.

## Binary

Download the archive for your system from the
[releases page](https://github.com/maximilianfeix/recoup/releases), unpack it and put
`recoup` in a folder on your `PATH`.

Every release has `checksums.txt` and a signed record of the workflow that built it:

```sh
sha256sum --check --ignore-missing checksums.txt
gh attestation verify recoup_*.tar.gz --repo maximilianfeix/recoup
```

The binaries are not signed by Apple or Microsoft. macOS may refuse to open a
download from the browser; `xattr -d com.apple.quarantine recoup` allows it.
Windows SmartScreen may show a warning.

## With Go

```sh
go install github.com/maximilianfeix/recoup@latest
```

## Remove

Delete the file. recoup keeps no settings or cache.
