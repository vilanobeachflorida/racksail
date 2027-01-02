---
title: "A panel on the internet"
description: "What to set up before people sign in from anywhere, what strangers get to see of the panel and what holds them off."
---

Customers of a hosting server sign in from wherever they are, so the panel is made to be on the internet. On a server with a public address it is from the start: the firewall keeps its port open, and it needs nothing in front of it. At home, it is once your router passes the port on.

This page says what to set up first, what strangers get to see and what holds them off.

## Before you let people in

1. **Add a second step to your own sign-in** under **Settings → Security**: an authenticator app, or a passkey once the panel has a name. Whoever gets hold of an admin's password can do all that the admin can, and a password used elsewhere too gets out when another site is broken into.
2. **Require a second step from everyone who manages others.** Under **Settings → Sign-in**, tick at least admins and resellers. They set theirs up the next time they sign in, before anything else works. [Hardening](../hardening/#require-a-second-step) has more on it.
3. **Choose where your security alerts go**, under **Settings → Security**, so you hear of a sign-in from a new device and of someone guessing at your password. Until you choose, they go nowhere.
4. **Give the panel a name.** Set [`hostname`](../../install/settings/#panel) in `racksail.toml` and point the name at the server in DNS. Once the server serves a site or an app at a name too, browsers open the panel without a warning, which nobody should learn to click away, and people can sign in with passkeys.
5. **Leave the updates on.** New releases of Racksail and Debian's security updates install by themselves unless you turn that off under [**Settings → Updates**](../../install/updates/).
6. **Keep the Network module on.** Every profile of the setup wizard turns it on, and it [bans addresses](../../modules/network/#bans) that keep failing to sign in.

At home, then have your router pass TCP port 8443 on to the server, or the port [`listen`](../../install/settings/#panel) names. The [setup wizard](../../getting-started/setup-wizard/#network) shows which ports lead to what.

Once someone has come from the internet, the panel reminds each admin whose password is all that protects their sign-in, under **Needs your attention** on the home screen. The reminder goes when they add a second step.

## What strangers see

- **The sign-in page**, with the name, logo and colors of your theme and the ways there are to sign in. On a server that has no admin yet, it asks for the setup code instead, which only the server's own screen and log show.
- **Whether the panel works.** `GET /api/v1/health` answers `ok` or `degraded`, for load balancers and uptime monitors. Which checks there are, which of them fail and why, it only tells people who may see the server.

Everything else needs a sign-in: the version the panel runs, the description of its API, and every operation but those that signing in, sign-in links and webhooks with a signature of their own are made of. Search engines are asked to leave the panel out.

Two things still tell something to someone who looks for it:

- **The files of the sign-in page** are those of the release, and every release is public, so comparing them gives the version away. Not announcing it keeps the panel out of lists of servers to try something on. What protects it is staying up to date.
- **The panel's own certificate**, which it serves where there is none from a public authority, says what the server is called. Which addresses it has at home, only people on its own networks get to see in it, and the file that [has devices trust it](../../install/trust/) is for them and for who has signed in.

## What holds them off

| Someone who | Runs into |
|---|---|
| guesses passwords | 20 tries at once from one address, then one every six seconds. Ten failures in a row [lock the user out](../sign-in/#lockouts-and-rate-limits) for 15 minutes, and ten from one address have the firewall [ban it](../../modules/network/#bans), for longer each time, and cut off the connections it has open |
| fails to sign in as someone on purpose, to lock them out | Passkeys and the browsers that person signed in with before, which [go on working](../sign-in/#lockouts-and-rate-limits) |
| signs in from hundreds of addresses at once, so nobody else gets a turn | Passkeys and, again, the browsers people signed in with before. The panel works on only so many other sign-ins at a time, so while that goes on, someone with a new browser may have to try more than once |
| looks for usernames | The same answer after the same time whether a name exists or not, and the same lockout |
| has someone's password | Their second step, and an alert to them about the new device |
| lures someone to another site | Cookies other sites can't use, passkeys that count at the panel's own address only, and a panel that refuses what other pages send |
| lures someone to a page that makes their browser fail to sign in, so the firewall bans them | A panel that looks at no sign-in another page sends, and [bans](../../modules/network/#bans) that don't count such ones at your websites |
| finds a browser left signed in | A question for the password or second step before anything sensitive, and sessions that end by themselves |
| sends more requests than anyone needs | Limits for each address and each user, which count a whole IPv6 network as one address |
| tries from thousands of addresses, to push your records out of the audit log | A [log](../users-and-roles/#the-audit-log) that counts what strangers try together once it is too much |
| floods the server with requests, to push everything else out of its journal | A journal that gets [only so many lines](../../install/settings/#log) about strangers' requests |
| floods your websites with requests, to fill the disk with their logs | [Access logs](../../modules/monitoring/#access-logs) that take only so much of it, and drop the oldest entries of that site first |
| opens connections and leaves them hanging, to use up the server's memory | A panel that hangs up on whoever keeps it waiting. It holds only so many connections and requests of strangers at once, and when there is no room left, those it has waited for the longest make way for the next |
| breaks into the panel itself | A process without privileges, and an agent that only runs checked operations and records each one. The [security model](../model/) has the whole of it |

## When a browser sends too many cookies

Browsers send a site's cookies to every port of its name, and to the names below it when the site asks them to. So a panel gets those of the apps on the same server, and those of a site at a name above its own. When there are so many that they're over 16 KB, or 32 KB at the panel's own port, the browser shows error 431, *Request Header Fields Too Large*, instead of the panel, until you delete the cookies of that name in it.

A site could do that to your people on purpose. So give the panel a name that isn't below one where others have a site: not `panel.example.com` when `example.com` is a customer's.

## When fewer people need it

A panel that only you and your colleagues use doesn't have to answer everyone. [`allow_from`](../hardening/#only-let-your-networks-reach-the-panel) refuses everyone outside your own networks before they see the sign-in page, and **Allowed addresses** under **Settings → Sign-in** does the same for signing in. Each user can have a list of their own, so admins can be held to the office while customers sign in from anywhere.
