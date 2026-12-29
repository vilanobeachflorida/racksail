---
title: "Performance"
description: "Measured defaults, recommendations, app presets, before-and-after comparisons and capacity tests."
---

The Performance module measures every site and database server on the machine every few minutes, says what slows them down and what to change, and measures every change it makes before and after, rolling back the ones that make things worse. Find it under **Performance** in the sidebar: the overview shows what to change now, the latest changes and the defaults measured for the server; **Suggestions**, **Before and after**, **App presets** and **Capacity tests** have screens of their own. Every site and every database server also gets a **Performance** tab.

It needs web hosting or databases, and works with what's on: sites are measured when web hosting is on, database servers when databases is. With hosting on, what it changes for an account's site stays within the account's plan; with backups on, a change that rewrites files is preceded by a snapshot.

## Measured defaults

Racksail doesn't give new sites and database servers fixed numbers. The module reads the server's memory and processors and counts what it runs, the PHP sites, the SQL servers and the memory they have, and works the defaults out from that:

| Default | How it's worked out |
|---|---|
| PHP workers a site gets | The memory left for PHP, once the system keeps 768 MB and the database servers and caches have theirs, shared between the PHP sites and divided by what a PHP request uses; at least 2, and at most four for each processor thread, or 32 |
| OPcache memory a site gets | 128 MiB, 64 MiB on a server with less than 2 GB, 256 MiB on one with 16 GB or more |
| Memory a shared SQL server gets | A quarter of the server's memory, or half on a server that runs no sites |
| Connections a shared SQL server takes | Enough for every PHP worker of the sites whose databases it holds, with a fifth to spare, and at least 100 |
| Memory an object cache gets | 64 MB, 128 MB on a server with 4 GB or more |

What a PHP request uses is estimated at 48 MB until the sites have been measured; from then on it's the 95th percentile of what their requests used. The overview shows the defaults and what they were worked out from.

A new PHP site gets the workers and OPcache memory measured for it unless its settings name their own, and a new database server gets the memory and connections. A site of an account with limits gets no more than its share: it splits the account's memory and processes with the account's other PHP sites, so it gets only the workers its share holds, and an OPcache of at most a quarter of its share of the memory. A site with a memory limit of its own gets only the workers that limit holds. The measured defaults are what the rules hold settings against, too: a shared server that runs with its engine's small default memory on a machine with room for much more gets a suggestion to take the measured amount.

## What is measured

A site is measured through what already runs for it, without touching its files or waking it:

- **PHP-FPM's status page.** Web hosting gives every PHP site's pool a status page on a socket of its own, which only Racksail reaches. It says how many workers the site has, how many were busy, how many requests waited for one and how often every worker was busy, and, for each worker, the memory and processor time of its last request. PHP before 8.0 doesn't serve it to Racksail, so those sites are measured partly.
- **The OPcache.** A small script the module installs in its own directory, which sites see read-only and no address reaches, is run through each site's pool to read the OPcache's memory, hit rate, the scripts it holds and how often it restarted for want of memory.
- **PHP-FPM's access log.** While the module is on, every PHP site's pool also writes an access log, `logs/php-access.log` in the site's directory, beside PHP's error log, with a line for each request PHP answered: when it finished, how long it took, the most memory it used, its share of the processor, its status, its method and its page. Turning the module on has web hosting write every PHP site's pool again with it. Each round reads only what was added since the last, and a log that passes 1 MiB is emptied where it is, as the account's own user. Slow requests and the memory PHP's requests use come from it, leaving out Racksail's own requests for the status page and the OPcache.
- **The edge's access log.** Response times and server errors come from what the edge answered for the site, leaving out the images, scripts and other files it serves itself, along with how much it answered from its page cache.

A site whose PHP isn't running, because it sleeps until its next visitor, is shown as asleep for that round rather than measured.

Slow requests are those slower than a second, or what the module's settings or the site's profile say. A site's slowest pages are listed on its **Performance** tab, by page, with how often each was slow, its average, its slowest time and the most memory one of them used. They are counted from PHP-FPM's access log, which records every request PHP answered once, with the memory it used. Until a site's pool writes that log, they're counted from the edge's access log, with the memory of PHP-FPM's workers' last requests added, and from those last requests alone, each once, when the edge's log can't be read either. PHP-FPM's own slow log isn't used: it traces the worker that's running late, which the sandbox every site runs in doesn't allow, so its count of slow requests would stay at nothing.

A database server is measured with its engine's own status: `mariadb-admin` or `mysqladmin` for the MySQL family, the statistics views for PostgreSQL, `INFO` for Valkey and the statistics of Memcached. That gives its connections against its limit, its queries a second, its buffer's hit rate, how much it writes temporary tables to disk, and for caches their hit rate, memory and evictions. The slow queries the databases module collects from each server's slow log, with the indexes that would help them, are what the rules read for slow queries.

Measurements are kept for 14 days unless the settings say otherwise. **Measure now** on a site's or server's **Performance** tab measures it at once rather than at the next round, and says what went wrong when it couldn't be measured. Anyone who may see a site's or server's performance can press it, and since measuring runs programs in the site's PHP pool or on the server, each is measured this way at most once a minute: pressing it again sooner says how long to wait.

## Suggestions

After every round, rules look at what was measured over the last minutes, day and week, and suggest what to change. Each suggestion says:

- what it is, such as *Raise PHP workers from 4 to 6*;
- what it rests on: the measurements, over which window, and where the rule draws the line;
- what to expect from it, such as fewer requests waiting for a worker and a lower 95th percentile response time;
- exactly which settings it changes, from what to what.

| Rule | What it looks for | What it suggests |
|---|---|---|
| php-workers-saturated | Every PHP worker busy, requests waiting for one | More workers, within the account's memory and the server's; when the account has no room, it says so instead |
| php-workers-idle | Far more workers than the site used in a week | Fewer, which leaves the memory to others |
| php-memory-tight | Requests using nearly all the memory one may | A higher memory limit, before requests fail |
| opcache-off | A PHP site running without the OPcache | Turning it on |
| opcache-memory-full | The OPcache out of memory, restarting or leaving scripts out | More memory for it |
| opcache-keys-full | The OPcache holding almost as many scripts as it may | Room for more |
| opcache-revalidate | A deployed site checking every script for changes on every request | Not checking; deploys clear the cache |
| page-cache | A WordPress, WooCommerce or Magento site with steady traffic answering everyone with PHP | Turning on the page cache |
| object-cache | An app that can use an object cache answering slowly | Giving it one |
| slow-requests | Pages slower than the slow-request line | Which ones, how often and how slowly |
| server-errors | A share of requests answered with server errors | Looking at the site's logs |
| db-buffer-small | A SQL server reading from disk what its buffer can't hold | A bigger buffer |
| db-buffer-oversized | A buffer many times the data it holds | A smaller one |
| db-memory-default | A shared SQL server on its engine's default memory | The measured default |
| db-connections-near-limit | Connections close to the limit, or more PHP workers than connections | A higher limit |
| db-tmp-disk | Many temporary tables written to disk | Keeping them in memory longer |
| db-slow-queries | Slow queries that an index would help | Which ones, and the indexes |
| cache-evictions | A cache dropping keys for want of memory while its hit rate suffers | More memory |

Suggestions that are worth doing soon show up in the inbox, once per site or server. Those that only say what was found, such as slow pages or server errors, have nothing to apply: the app's own code or queries are what to look at.

**Apply** on a suggestion previews it like any other change: every setting it changes, and what else the change does, such as restarting a database server or reloading the site's PHP. Applying it makes the change and starts its before-and-after comparison.

## Before and after

Every change the module makes, whether a suggestion, an app preset, a one-click cache or auto-tune, is measured for an hour after it and compared with the hour before. Each measurement the change is about, such as the 95th percentile response time or the buffer's hit rate, gets a verdict, given which way is better for it, and moves of less than 10% count as unchanged. With too few measurements on either side, the comparison is inconclusive.

A change that makes things worse is rolled back on its own: the settings it replaced are put back, those that still hold its values, and what it made, the site's object cache or app preset, is removed. A setting someone changed again since is left as it is. Racksail rolls a change back for whoever made it, with no more access than they have now, and auto-tune's changes within the site's or server's own account. A change made with an API token is rolled back only while the token works, and with no more than the token allows, its permissions and its accounts. When whoever made the change is gone, turned off or no longer allowed to make it, or the change was made by an automation, an add-on or the assistant, it waits in the inbox for you to **Keep** it or **Roll back**, and so does every change when a site's or server's profile leaves the decision to you. Since a rollback puts back the settings a comparison recorded, only someone who may change a site or server can record a change of its settings.

**Before and after** lists every comparison with its verdict, and each one shows its measurements before and after, a chart of the time around the change, and the settings it changed. A rollback can be undone from the change history like any other change.

## Profiles

A site or database server works with the module's settings until it has a profile. **Add a profile** on its **Performance** tab makes one, which says:

- **Requests count as slow after** so many milliseconds, for the site's slow requests.
- **Rules to leave out**, whose suggestions aren't made for it.
- **When a change makes things worse**: roll it back on its own, or leave it to you; how much worse, in percent, counts as worse; and how long a change is measured.
- **Auto-tune**, off unless turned on.

### Auto-tune

With auto-tune on, Racksail applies the suggestions that are safe to apply on its own, one at a time, each with its before-and-after comparison that rolls it back when it makes things worse. Those are the ones about a site's PHP workers and OPcache, a SQL server's memory, connections and temporary tables, and a cache's memory. Turning the page cache on, adding an object cache, a higher PHP memory limit, fewer workers or a smaller buffer, and what only reports, are left to you.

Auto-tune stays within bounds: the account's plan and the server's memory, as every change does, and the profile's own most workers, OPcache memory, server memory and connections. After a change it leaves the site or server alone for 24 hours unless the profile says otherwise, and never while a comparison is measuring. A rule whose change was rolled back isn't applied again for a week. The profile can also name the only rules auto-tune may apply.

Auto-tune changes the site's or server's settings on its own, so only someone who may change them can turn it on or let it change more. Letting it change more means letting it apply a rule it couldn't before, whether by naming more rules or every rule or by no longer leaving out a rule it may apply, a higher bound, or a shorter cooldown. A bound left to the measured default counts as higher whenever a profile moves to it or away from it. Someone who may manage performance and nothing else, such as a token limited to it, can still make a profile, turn auto-tune off, narrow it, leave rules out and change the rest of the profile.

## App presets

The module ships presets for WordPress, WooCommerce, Laravel and Magento, with settings measured for each app and why they are what they are:

| Preset | PHP memory limit | OPcache | Checks scripts for changes | Page cache |
|---|---|---|---|---|
| WordPress | 256 MiB | 192 MiB, 16229 scripts | Yes, as plugins update in place | 10 minutes, never the dashboard, sign-in or REST API, or signed-in visitors |
| WooCommerce | 512 MiB | 256 MiB, 32531 scripts | Yes | 10 minutes, never the cart, checkout or account pages, or visitors with a cart |
| Laravel | 256 MiB | 192 MiB, 32531 scripts | No; deploys clear the cache | Off |
| Magento | 2048 MiB | 512 MiB, 65407 scripts | No | 15 minutes, never the admin, checkout, customer pages or APIs |

**App presets** applies one to a PHP site, through the preview. What the account's plan or the server can't give is held back rather than refused: a memory limit that, with all the site's workers, would take more than the account has, more OPcache than its share, or the page cache on a plan without it. The applied preset lists what it held back. Removing it puts back the settings it replaced.

The catalog's **tuning presets** install the same presets from **Marketplace**, and the presets are recipes like any other, so a preset of your own can be added to a catalog of yours.

## In one click

A PHP site's **Performance** tab turns these on with one click each, previewed first and measured before and after:

- **Page cache.** The edge answers visitors who aren't signed in from its memory, with the cookies and pages the site's app needs left out, as the presets list them. It takes the account's plan to include the page cache.
- **Object cache.** A Valkey server of the site's own, which the databases module runs on a socket only the site's account reaches, with 64 or 128 MB as measured. It takes the account's plan to include the object cache; a plan without it is refused. The site's settings tell its app where the cache is: Laravel reads `REDIS_HOST`, `REDIS_PORT` and `CACHE_STORE` as they are, and the PHP extension is added to the site. For WordPress, an object cache plugin such as Redis Object Cache reads `WP_REDIS_SCHEME`, `WP_REDIS_PATH` and `WP_CACHE_KEY_SALT` once `wp-config.php` defines them from the environment, for example `define('WP_REDIS_PATH', getenv('WP_REDIS_PATH'));`. Removing the cache removes its server too; one removed while the databases module is off keeps its server, stopped with that module, until the module is on again and the next round removes it. Removing it also puts back the site's settings it replaced, which only Racksail records. A change to the cache keeps that record as it is, whatever the change says, and removing a cache puts back only the settings a cache sets.
- **Image optimization.** The site's JPEG and PNG images are made smaller with jpegoptim and OptiPNG without changing a pixel, run as the account's own user in its sandbox, and each run looks only at images added or changed since the last. What changes how an image looks stays: a photo's Exif data, which says which way up it is, and every color profile. Comments, IPTC and XMP data go. Its settings can recompress JPEG images at a quality you choose, which changes them and so takes a snapshot first, write WebP copies beside them, which keep the Exif data and color profile too, and run daily or weekly. The tools are installed from Debian on the first run.

## Capacity tests

A capacity test finds how many requests a second one of your sites answers well. It sends a growing load through the edge on this server, in steps up to the most requests at once you choose, and stops at the first step where the 95th percentile response time or the share of failed requests goes past your limits; the capacity is the best step before that. Every step's requests, response times and failures are kept, with the capacity of the last 20 runs.

A test loads only a site of its own account, at one of the names the edge serves the site at, and the requests never leave the server. The site's visitors share it with the test while it runs, so run it when the site can take the load. The load generator, [oha](https://github.com/hatoo/oha), is downloaded on the first test and checked against the size and checksum Racksail pins for it.

Each step runs the load generator as `nobody`, sandboxed, in a unit of its own within the slice of the site's account. The account's limits bound the test as they bound the site, and the unit has its own on top of them: 512 MB of memory, two CPUs' time and 256 tasks. The load generator shares what the account may use with the site's PHP workers, so on an account with tight limits the capacity found is lower than visitors from elsewhere would get. It reaches the server's own loopback addresses and no others, so a page that redirects to another name can't take the load off the server either. One test runs on a server at a time. A test asked for while another runs, of any site, is refused and says so. So is one asked for while a step started before the agent last restarted still runs, which systemd ends after the step's time and a minute.

## Settings

Under **Settings → Performance**:

| Setting | What it does |
|---|---|
| Measure every, in minutes | How often sites and database servers are measured, every five minutes unless changed |
| Keep measurements for, in days | 14 days unless changed |
| Requests count as slow after, in milliseconds | 1000 unless changed; a profile can say otherwise for its site |
| Leave new sites' PHP workers and OPcache to web hosting's own defaults | Off unless changed, so new sites get the measured defaults |

## Turning the module off

Turning the module off stops measuring, the rules, comparisons and auto-tune, and has web hosting write every PHP site's pool again without its access log. It keeps everything else: the settings it changed stay as they are, as do object caches and presets, and the access logs already written stay in the sites' logs. Removing it also removes the script it read the OPcache with, and uninstalls the load generator and the image tools it installed, unless something else uses them.
