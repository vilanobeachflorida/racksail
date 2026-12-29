---
title: "Quick start"
description: "Install Racksail on a server and put your first site online."
---

This page takes you from an empty server to a site served over HTTPS. It takes about fifteen minutes, most of it waiting for downloads.

## 1. Get a server

You need a machine with at least 1 CPU, 1 GB of memory and 20 GB of disk, on amd64 or arm64; 2 CPUs, 4 GB and 40 GB are better. It can be a cloud server, a virtual machine or hardware in your home or rack. See [Requirements](../../install/requirements/) for the network and the ports.

## 2. Install Racksail

Pick the way that fits the machine:

- **A machine you can boot from a USB stick or an ISO**: [install from the ISO](../../install/iso/). It erases the disks you choose and sets up Debian 13 and Racksail together.
- **A server that already runs a fresh Debian 13**, such as a cloud server: [convert it](../../install/existing-server/) with the install script. The [Download page](../../install/download/) gives the newest release's tag, to put in place of `<tag>`:

  ```sh
  curl -fsSLO https://github.com/vilanobeachflorida/racksail/releases/download/<tag>/install.sh
  sudo sh install.sh --channel beta
  ```

  Until Racksail's first stable release, the newest one is a beta, so the script needs `--channel beta`.

- **A new cloud server**: give it [cloud-init user data](../../install/cloud-images/) that runs the conversion on its first boot.

At the end, the installer shows the panel's address, such as `https://203.0.113.10:8443`.

## 3. Finish the setup in the browser

Open the panel's address. Your browser warns about the certificate the first time, because the server signed it itself. On a home network, choose **Does your browser warn about this page?** on the page and [give your device the server's certificate](../../install/trust/), once. On the internet, the panel's address gets a short-lived certificate from Let's Encrypt as soon as the server serves a site, or an app at a name, and the warning goes away. To reach the panel at a name, give it its hostname as [`panel.hostname`](../../install/settings/#panel) in `racksail.toml`: while the server serves sites, it then serves the panel at that name on port 443 too, such as `https://panel.example.com`, with a certificate from Let's Encrypt.

The [setup wizard](../setup-wizard/) asks which modules to turn on, checks the server's name, its nameservers and how the internet reaches it, offers the assistant, makes the backup key and chooses where backups go, and connects a notification channel. Each step shows what it will change before it does.

## 4. Open an account

Every site belongs to an account, which holds its files and keeps them apart from other accounts'. A new server has none, so open one first: at the end of the wizard, choose **Open an account**, or go to **Accounts** and choose **Open an account**. A name is all it needs; limits and an owner who signs in can follow.

## 5. Create a site

Choose **Create a site** at the end of the wizard, or press <kbd>⌘K</kbd> (<kbd>Ctrl+K</kbd>) anywhere and type "new site". While there's no account yet, the screen offers to open one instead.

1. Enter the domain, such as `blog.example.com`. If the domain doesn't point at the server yet, the site still gets a temporary address under the server's hostname, so you can work on it now.
2. Choose a stack: static files, PHP, Node.js, Python or another runtime. Racksail installs the runtime the first time a site uses it.
3. Review the preview. It lists everything the change does: the account directories, the service, the runtime it downloads with its size, and the certificate.
4. Apply it. The job's progress appears in the jobs drawer, and the site's page shows its address when it's live.

When the domain's DNS points at the server, Racksail gets the certificate on its own. If Racksail hosts the domain's DNS, it creates the records for you.

## Next steps

- Deploy the site from Git, or upload files with the file manager or SFTP.
- Add mailboxes for the domain in **Mail**.
- Install an app such as WordPress or Nextcloud from the **Marketplace**.
- Read [Concepts](../concepts/) to see how changes, previews and undo work everywhere in the panel.
