# Check a File Browser database

`shelflatch-check` shows who may see what in the database of an original File Browser v2: the folder of each user,
the rules, the permissions and the share links. Use it before you move to any other program, and compare
afterwards.

It opens the database read-only, writes no files and does not use the network.

```sh
cp filebrowser.db copy.db          # stop File Browser first
shelflatch-check copy.db
```

With Docker, the database is the file you mounted as `/database.db` or `/database/filebrowser.db`.

## Share the result

```sh
shelflatch-check --hide-names copy.db
```

This prints only numbers and fixed words. It holds no user names, folders, rules, link addresses or passwords.

## Options

| Option | Meaning |
|---|---|
| `--hide-names` | Leave out names, folders and rules |
| `--files DIR` | Also check that the folder of each user exists below `DIR` |
| `--json` | The same as JSON |

Exit code: 0 if everything can move to Shelflatch, 3 if some points need a decision, 1 if the check failed.
