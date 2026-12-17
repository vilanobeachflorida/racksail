# Services

Shared services sites and apps use: database engines such as MariaDB, MySQL, Percona Server and PostgreSQL, and caches such as Valkey and Memcached. A service's recipe creates the server resource (`databases.server` for the engines) with its settings; the module installs the software from the pinned upstream source the first time something needs it.

Rules for services, besides the catalog's:

- A health check of the service itself, usually a `unit` or `tcp` check.
- An install test.
- `upgrade.strategy` is `snapshot-then-replace` for anything that keeps data, and `uninstall.keepData` is `true`. The snapshot is taken when an upgrade changes the item's version. The official items are one per engine version, with that version as theirs, so their upgrades are new revisions of the recipe that leave the server on its version, take no snapshot and say so; databases are kept by their own dumps in backups.
- A version with a published end of life names it in its `description`, and one past it says so in its summary too, and stays for the databases that can't move yet. Whether the end has come is judged as of a fixed day, `recipestest.ItemsAsOf`, not the day the tests run, so the items don't change on their own; the catalog workflow's daily job moves it to the day it runs and writes them again.
- When the table changes an item without changing its version, the writer gives its recipe the next `revision`, which the catalog index lists, so panels that installed it offer the upgrade. It is counted from the recipe as `main` has it where the branch last shares history with it, the newest of `main`, `origin/main` and `upstream/main` the checkout has, so writing the items again, or more commits on the branch, add none. When HEAD has a revision further on than they allow, the writer stops until `main` is fetched rather than take the revision back. A checkout with none of them counts from HEAD, except in GitHub Actions, where the writer stops instead, so CI's checkouts have the whole history.

```
services/postgresql-17/
  recipe.yaml
  icon.svg
```

The official items are written from the databases module's engines table, one for every engine version the module runs, so a version added there is a new item and a version dropped goes. Each starts with a comment saying so, and the writer only ever removes directories whose recipe starts with it, so an item kept here by hand stays. `go test ./modules/databases -update` rewrites them, and the module's tests install each one on a simulated server and wait for its health checks. Change the table or the writer in `modules/databases/catalogitems_test.go`, not the recipes. The patch releases of MySQL, Percona Server and MariaDB that the module downloads are in a table of their own, where new ones [go in by themselves](../README.md#what-racksails-modules-install).
