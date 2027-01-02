---
title: "Opening the panel without a warning"
description: "Why browsers warn about a server on a home network, and the small file that has your devices trust it."
---

A browser knows who it talks to by a certificate that somebody it trusts has signed. For a name on the internet, such as `panel.example.com`, that's Let's Encrypt, and Racksail [gets one by itself](../settings/#panel). At home there is nobody to ask: every network has a `192.168.1.10`, and no one outside can tell whose server is behind yours. So the browser warns about the panel, and won't save your password for it.

Every server therefore has a certificate authority of its own, which signs the panel's certificate. Give its file to a device once, and that device opens the panel without a warning, whichever of the server's names and addresses you use, and the [apps at the server's ports](../../modules/containers/#without-a-host-name) too. The same goes for sites and apps you give a name of your home network's, such as `photos.lan`.

## Give the file to a device

1. Open the panel on that device, past the warning.
2. Choose **Does your browser warn about this page?** on the sign-in page. When you're signed in already, go to **Settings → Certificates**.
3. Choose **Download the certificate**, and follow the steps below the button. They're there for Macs, iPhones and iPads, Windows, Android, Linux, and Firefox.
4. Open the panel again. If the browser still warns, quit it and start it again first.

Every device needs the file once, and a computer that several people sign in to needs it for each of them.

### Make sure it's your server's

The first time, the file comes over a connection that nothing vouches for yet. On your own network that's usually good enough. To be certain, compare the certificate's SHA-256 fingerprint, which the device shows when you open the file, with the one the server gives you when you ask it directly, over SSH or at its own screen:

```sh
racksail certificate authority
```

The command needs [an API token](../../api/cli/#sign-in), like everything the `racksail` command asks of the panel.

### Away from home

The file tells what your server is called at home, so someone on the internet gets it only after signing in, under **Settings → Certificates**, and the sign-in page doesn't offer it there. Nor does it at a name such as `panel.example.com`, where browsers don't warn. Best give the file to your devices while they are at home: they trust the server everywhere then.

## What it can vouch for

Trusting an authority is a big thing to ask, so this one can do very little. It signs for this server's own names and addresses, for private addresses, and for names that only mean something on a private network, such as those ending in `.local`, `.lan`, `.home.arpa` and `.internal`. The file itself says so, and browsers refuse anything else it might sign: nobody could use it to pass for your bank, not even someone who had broken into the server.

Its key is kept with the panel's secrets, encrypted, and never leaves the server. Each server makes its own, so trusting one of your servers says nothing about another.

## When things change

- **The server's address or name changes**, as when your router gives it another address: nothing to do. The panel has a certificate for the new one within a few minutes, and your devices trust it already.
- **The certificate runs out:** nothing to do either. The panel's lasts a year and is renewed a month before its end. The authority itself lasts ten years, and **Settings → Certificates** tells you two months ahead to make a new one.
- **The server's clock is wrong**, as after its battery went flat: nothing to do. Your devices go by their own clocks, and the authority they trust stays.
- **The server gets an address or a name on the internet** after you downloaded the file: it can't vouch for that one. **Settings → Certificates** then says where browsers still warn, and **Make a new one** makes an authority that vouches for it too. A name with a certificate from Let's Encrypt doesn't need this.
- **The key may have got out**, as when someone else had access to the server: make a new one, and delete the old one from your devices. It's called "Racksail on" there, with the server's name and the day it was made.

After making a new one, every device needs the new file. The sites and apps with names of your home network's get their certificates from it within a few minutes. Delete the old one from a device too when you stop using the server.

A panel with [a certificate of its own](../settings/#panel) in `racksail.toml` goes on serving that one.

## The racksail command on another computer

On a computer that trusts the authority already, the [`racksail` command](../../api/cli/) does too. Where it doesn't, as in a script on another server, name the file when you sign in, and the profile keeps it:

```sh
racksail login --server https://192.168.1.10:8443 --ca-file ~/Downloads/racksail-nas.crt
```

It can fetch the file as well: `racksail certificate download-authority > racksail.crt`.
