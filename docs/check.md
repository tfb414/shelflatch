# Check a File Browser database

`shelflatch-check` shows who may see what in the database of an original File Browser v2: the folder of each user,
the rules, the permissions and the share links. Use it before you move to any other program, and compare
afterwards.

It opens the database read-only, writes no files and does not use the network.

## Get it

Download the archive for your computer from the
[releases](https://github.com/tfb414/shelflatch/releases), or in a terminal:

```sh
# One of: linux-amd64  linux-arm64  linux-arm  darwin-arm64 (Apple Silicon)  darwin-amd64 (Intel Mac)
P=linux-amd64
curl -LO https://github.com/tfb414/shelflatch/releases/latest/download/shelflatch-check-$P.tar.gz
curl -LO https://github.com/tfb414/shelflatch/releases/latest/download/SHA256SUMS
grep "check-$P.tar.gz" SHA256SUMS | sha256sum -c     # on a Mac: shasum -a 256 -c
tar -xzf shelflatch-check-$P.tar.gz
```

The Mac program is not signed by Apple. If you download it with a browser, macOS blocks it; with `curl` it does not.
There is no Windows download, because nobody has tested it there. Copy the database to another computer instead.

## Use it

```sh
cp filebrowser.db copy.db          # stop File Browser first
./shelflatch-check-$P/shelflatch-check copy.db
```

With Docker, the database is the file you mounted as `/database.db` or `/database/filebrowser.db`.

## Share the result

```sh
./shelflatch-check-$P/shelflatch-check --hide-names copy.db
```

This prints only numbers and fixed words. It holds no user names, folders, rules, link addresses or passwords.

## Options

| Option | Meaning |
|---|---|
| `--hide-names` | Leave out names, folders and rules |
| `--files DIR` | Also check that the folder of each user exists below `DIR` |
| `--json` | The same as JSON |

Exit code: 0 if everything can move to Shelflatch, 3 if some points need a decision, 1 if the check failed.
