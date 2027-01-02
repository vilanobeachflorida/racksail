---
title: "Sign-in and two-factor"
description: "Passwords, passkeys, one-time codes, recovery codes and sessions."
---

Everyone who uses the panel signs in as a user of their own: with a password, a passkey or an outside provider, then a second step when they have one. Programs use [API tokens](../api-tokens/) instead.

## The first admin

A new panel has nobody to sign in as, so it makes its first admin one of two ways:

- **From the installer.** The account in the installer's answers becomes the first admin, with the password and SSH keys it was given there. The installer hands over the password's hash, never the password.
- **With a setup code.** Without an account from the installer, `racksail panel` prints a one-time setup code in its log, and the server's console shows it too:

  ```
  No admin yet. Open the panel and create the first admin with this one-time setup code:

      WHMZ3-WY84P-SM8XB-95KJ9
  ```

  Open the panel, type the code, and choose the admin's username and password. The code works once; it's gone as soon as the first admin exists, from the console too.

Either way the first admin is a user like any other, added through the change pipeline, so the audit log shows where they came from.

## Ways to sign in

| Way | What it takes |
|---|---|
| Password | The username and password. Passwords are hashed with Argon2id; hashes the installer brought from Debian (yescrypt or SHA-512 crypt) keep working and are replaced with Argon2id ones the next time the person signs in |
| Passkey | Nothing to type: the browser offers the person's passkeys for the panel, and their fingerprint, face, device PIN or security key confirms it. A passkey is a second step in itself, so it signs in on its own |
| Outside provider | The provider's own page, such as an OpenID Connect provider's, or a username and password a directory such as LDAP checks. An admin connects providers under **Settings → Sign-in**, from the [LDAP and OpenID Connect add-ons](../outside-providers/) of the official catalog |

A password needs at least 10 characters, more than a few different ones, and nothing close to the username or to the passwords everyone tries first. A few unrelated words make one that's strong and easy to remember.

**Keep me signed in** keeps the session after the browser closes, until it ends by itself. Leave it off on computers other people use.

## Second steps

A second step means a stolen password isn't enough to sign in. People set theirs up under **Settings → Security**:

- **An authenticator app**, such as Aegis, Google Authenticator or 1Password: scan the QR code, then type a code the app shows to turn it on. Codes change every 30 seconds.
- **Passkeys**, up to 20 per person. They work at the panel's own address only: the [`hostname`](../../install/settings/#panel) it has, at port 443 or the one the panel listens on. Without a hostname, that is the name you open it at, at the panel's own port.
- **Second steps add-ons provide**, such as approving a sign-in on a phone, when an admin has connected one.

Setting up the first second step gives the person 10 **recovery codes**. Each signs in once in place of the second step, for when the phone is lost; keep them apart from the phone, and make new ones under **Settings → Security** when they run low. The panel keeps only keyed hashes of them, with a key of the person's in the encrypted secrets store, so the panel's database alone can't be used to guess them.

The sign-in policy can require a second step for some roles. Someone with such a role who has none yet must set one up right after signing in, before anything else in the panel works.

### Trusted browsers

**Trust this browser**, on the second step, skips the second step in that browser for the number of days the sign-in policy says, 30 to start with, signing in with a password and through an outside provider's page alike. Trusted browsers are listed under **Settings → Security**, where you can stop trusting any of them.

## Sessions

A session lives in a cookie the browser keeps for the panel only: it's `HttpOnly`, so scripts can't read it, `Secure` over HTTPS, and `SameSite=Strict`, so other sites can't use it. Its name starts with `__Host-Http-` over HTTPS, so browsers take it only from an answer over HTTPS at that very address, never from a script or from another name. So does the one that marks a browser you signed in with before. The panel gives the session a new secret whenever the person signs in, confirms it's them, or starts or stops viewing the panel as someone else, and when their roles change, so a session always acts with what its person may do now. When roles change, requests already on their way with the secret before still go through for 30 seconds, and of several at the same moment only one gives the session its new secret, so the browser never ends up with one the panel doesn't know. Confirming it's you ends the secret before at once, so a copy of the old cookie gains nothing from it.

A session ends after an hour without activity, or 12 hours after signing in however active the person is; the sign-in policy changes both. **Settings → Where you're signed in** lists every session with its browser, address and when it was last used, and signs out any of them, or all but the current one. Changing your password can sign you out everywhere else too.

Requests that change something must come from the panel's own pages: the panel refuses those another site's page sends, from what the browser says about where a request comes from. Its pages load nothing from elsewhere, under a strict Content Security Policy.

## Confirming it's you

Sensitive changes ask the person to confirm it's them, unless they did in the last 10 minutes. They are:

- changes to how someone signs in: a first password for someone who has none, second steps, passkeys, API tokens, SSH keys, outside sign-ins and where security alerts go;
- a new email address for anyone, your own included, since outside sign-in may match people by it the first time they sign in; a new name or language doesn't ask, and neither does undoing one, unless the undo also puts back later changes of the user;
- adding, changing and deleting users, opening an account with an owner, and helping users back in;
- viewing the panel as someone else;
- changes the change pipeline rates critical, such as deleting an account.

The person confirms it the ways they sign in:

| Way | How |
| --- | --- |
| Password | Their password on the panel |
| Authenticator app | A code from the app |
| Passkey | One of their passkeys, as when signing in |
| Second step from an add-on | The add-on's check, such as a code it sends or an approval on their phone |
| Outside directory | Their password at a directory they sign in with, such as LDAP; the directory checks it |
| Outside provider's page | Signing in again on the page of a provider they sign in with, such as OpenID Connect, which asks for a new sign-in, so a session they still have there doesn't count; the browser then comes back where it was, and the person tries what they were doing once more |

Nobody is asked for a password they don't have: someone who signs in only through outside providers confirms it with them. That includes setting up a second step their role needs before the panel opens. Ten wrong answers in a row stop passwords and codes here for 15 minutes ([Lockouts](#lockouts-and-rate-limits)), and signing in on a provider's page as someone else counts as one. Until then, only a passkey or a provider's page confirms it.

A provider's page confirms it only with a sign-in made after the browser left for it: a session the person still has at the provider, as in a browser left open, isn't them confirming it now. The OpenID Connect add-on asks the provider for a new sign-in, and the panel checks when the provider says it happened. A provider that says nothing of when, after being asked, or says it was before, doesn't confirm it, and that doesn't count as a wrong answer. A provider from an add-on that can't ask for a new sign-in confirms it with whatever session the person has there, unless it says that session is from before.

A first password for someone who has none is a way in that no outside provider checks, so it takes confirming it's them too: a session left open, or a copy of its cookie, can't add one. Someone left with nothing to confirm it with, as when the add-on of the provider they sign in with isn't running, adds one only in the 10 minutes after signing in.

A preview never asks: only an operation that answers `dryRun=true` with a preview counts as one, and asking any other operation for a dry run changes nothing about what it needs.

API tokens never ask either, since they can only do what they were given. A token can't change how its own person signs in at all, whatever its permissions: their password, second steps, passkeys, other API tokens, SSH keys, email address, outside sign-ins or security alerts. It can only revoke itself. With permissions to manage other users, such as `core.user.add_ssh_key` or `core.user.reset`, it changes theirs as you could in the panel, and they get an alert about SSH keys someone else added.

## Lockouts and rate limits

Ten failed sign-ins in a row lock a user out for 15 minutes, and the person gets an alert. Until it ends, signing in with a password answers `auth.locked`, with the minutes left in its message and the seconds in its `Retry-After` header. Wrong passwords count the same whether the panel checks them or an outside directory does, and a lockout stops the directory's password too. Guesses at the same user wait for each other, so sending many at once gets no more of them looked at. An admin can end a lockout early by helping the user back in, and restarting the panel ends all of them.

Usernames aren't secret, so someone could fail to sign in on purpose, over and over, to keep a user out. Two ways in stay open to the user all the same:

- **A passkey**, which nobody can guess.
- **A browser they signed in with before.** It has ten tries of its own, whatever goes on elsewhere, and all the browsers of a user have fifty between them; once those are used up, it counts as any other. A cookie marks it, for as long as browsers keep one, which is about a year after the last sign-in there. The mark does nothing else: the password and the second step are asked for as everywhere.

Confirming it's you, and giving your current password to change it, count apart from signing in, so neither stops the other. Ten wrong passwords or codes in a row stop both for 15 minutes, in all of your sessions: a session left open can't be used to guess your password. The panel answers `auth.confirm_locked` then, and you get an alert, since whoever it was had a session of yours. A new password is checked before the current one, so a guess can't be tried without changing it.

Each address may try only so often as well: 20 tries at once, then one every six seconds. Signing in, using a sign-in link, confirming it's you and giving the current password to change it each count as a try, and so does starting a second step from an add-on, which may send a code or a push each time. An IPv6 network of 64 bits counts as one address, and a block of 48 bits has as many tries as eight. Past that, the panel answers `core.rate_limited` with the seconds to wait, in the answer and in its `Retry-After` header, as the API's own rate limit does. It does so too while it has too many sign-ins with a password to check at once, whatever address the next one comes from, except in browsers its user signed in with before.

Which usernames exist, a refused sign-in doesn't tell. Failed sign-ins lock out a name nobody has just as they do a user's, and a refusal takes a second, whether the panel, an outside directory or nobody checked the password. Only a directory that needs longer than that to answer shows, by how long it takes, which names have no password here.

## Alerts

People choose under **Settings → Security** where their security alerts go, such as an email channel: sign-ins from a device they haven't used before (or every sign-in, or none, as the sign-in policy says), lockouts, recovery codes used, and new or changed passwords, second steps, passkeys, API tokens and SSH keys. Each alert says what happened and from where, so a change they didn't make stands out. The channels to choose from are the notification channel types the panel has, from Racksail's notifications and from add-ons that send notifications; until there is one, alerts have nowhere to go, and the security settings say so.

## Getting back in

Someone who forgot their password or lost their second step asks an admin, a reseller or their account's owner, who opens their user and chooses **Help them back in**. That can make a **sign-in link** to choose a new password with, sign them out everywhere, remove their second steps, revoke their API tokens and end a lockout. A sign-in link works once, for a day; one made for a new user works for a week. Whoever makes it passes it on, privately.

Whoever may help someone back in can also **set a password** for them on their user's page, which signs them out everywhere, and ask them to choose their own when they next sign in. Until they do, they can't do anything else in the panel. Nobody sets their own password this way: that's **Settings → Profile**, which asks for the current one.

## The sign-in policy

Admins set how everyone signs in under **Settings → Sign-in**:

| Setting | What it does | To start with |
|---|---|---|
| Sign out after inactivity | Minutes without a request before a session ends | 60 |
| Sign out after | Hours after signing in that a session ends, however active | 12 |
| Trust a browser for | Days a trusted browser skips the second step; 0 turns trusting browsers off | 30 |
| Confirming it's you lasts | Minutes before sensitive changes ask again | 10 |
| Failed sign-ins before a lockout | In a row | 10 |
| Lockout lasts | Minutes | 15 |
| Second step required for | Roles whose users must set one up first | none |
| Allowed addresses | Networks people may sign in and use API tokens from; the server itself is always allowed. The panel refuses a list that leaves out where you're connected from | anywhere |
| Sign-in alerts | From a new device, every time, or never | from a new device |
| Longest an API token lasts | Days; 0 lets tokens last until they're revoked | 0 |

Each user can also have addresses of their own to sign in from, under their user's details. [Hardening](../hardening/) shows these settings put together.
