# Test catalog

A small catalog laid out like the official one, which the marketplace's tests sign, serve and install from on a simulated server. Its items install resources of the `notes` module the tests define, an add-on of the add-on runtime and a theme, and between them have every flag, license class and requirement the marketplace handles:

| Item | What it tests |
|---|---|
| `notes` | An open source app with inputs, a password among them, installed into an account or onto the server |
| `shop` | Software that is free to use but not open source, which needs its license accepted |
| `huge` | Requirements the server doesn't meet: memory, an architecture and a hardware feature |
| `archive` | More free disk space than the server has |
| `old-notes` | An item the tests mark broken |
| `notes-engine` | A service that only the server can have |
| `site-notes` | An add-on, for the server or an account, with the permissions it asks for |
| `note-mirror` | An add-on that asks for secrets and provides a capability, which only a server admin may install |
| `sunrise` | A theme with a logo |

The tests write new versions of these files where they need them, and mark items featured, broken or unmaintained in the index they build.
