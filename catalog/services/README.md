# Services

Shared services sites and apps use: database engines such as MariaDB, MySQL, Percona Server and PostgreSQL, and caches such as Valkey and Memcached. A service's recipe creates the server resource (`databases.server` for the engines) with its settings; the module installs the software from the pinned upstream source the first time something needs it.

Rules for services, besides the catalog's:

- A health check of the service itself, usually a `unit` or `tcp` check.
- An install test.
- `upgrade.strategy` is `snapshot-then-replace` for anything that keeps data, and `uninstall.keepData` is `true`. The snapshot is taken when an upgrade changes the item's version. The official items are one per engine version, with that version as theirs, so their upgrades are new revisions of the recipe that leave the server on its version, take no snapshot and say so; databases are kept by their own dumps in backups.

```
services/postgresql-17/
  recipe.yaml
  icon.svg
```

The official items are written from the databases module's engines table, one for every engine version the module runs, so a version added there is a new item and a version dropped goes. `go test ./modules/databases -update` rewrites them, and the module's tests install each one on a simulated server and wait for its health checks. Change the table or the writer in `modules/databases/catalogitems_test.go`, not the recipes.
