---
title: "Assistant"
description: "Chat, providers, local models, model downloads, Claude Code with your own subscription, the MCP server and diagnostics."
---

The assistant module docks a chat beside every screen of the panel. It answers with a model that runs on the server itself, through [llama.cpp](https://github.com/ggml-org/llama.cpp), or with a provider you connect: any OpenAI-compatible API, Anthropic or Google Gemini. It works through the panel's API with the permissions of whoever is talking to it, so it sees and does only what they could, and every change it proposes is a change set they review before it's applied. It also explains errors where they appear, runs diagnostics that end in a report, searches this documentation, and serves the API's tools to assistant apps outside the panel over MCP. If you have a Claude subscription, it can also run [Claude Code](#the-assistant-terminal) beside the panel's screens, signed in with your own account.

Turning the module on installs nothing. llama.cpp is installed the first time you set up the local model service, and models are downloaded only when you choose one.

## Where answers come from

The assistant needs at least one model: a provider's, a local one, or both. Until it has one, the dock, the assistant's screen and its settings say so, with links to add a provider or download a model, and only its own commands, such as `/docs` and `/help`, answer; diagnostics run all the same. Having no model yet is a state, which the status's `configured` reports, not a failure: the panel's health stays fine. Once the local model service has a model, the health report's `ai.local` check fails while the service doesn't listen. The status's `localDown` says when the service is down: it doesn't listen, or llama.cpp or the proxy in front of it failed, which the service's log under **Monitoring → Logs** says more of. A service that sleeps until it is asked isn't down.

### Providers

Open **Assistant** in the sidebar, then **Providers**, and choose **Add a provider**:

| Type | For | Address when left out |
|---|---|---|
| OpenAI-compatible | OpenAI, OpenRouter, Mistral, Groq, and servers that speak the same API, such as Ollama, LM Studio and vLLM | `https://api.openai.com/v1` |
| Anthropic | Anthropic's API | `https://api.anthropic.com` |
| Google Gemini | Google's Gemini API | `https://generativelanguage.googleapis.com` |
| An add-on's | A provider an installed add-on adds at `provide.ai`, listed by its name, such as one with an API of its own | None: the add-on reaches its API |

Give the provider a short **name**, which models are chosen by: a provider called `openai` offering `gpt-4o-mini` makes the model `openai/gpt-4o-mini`. List the models it offers by the names the provider gives them. The **API key** is kept encrypted with the panel's other secrets and never reaches the browser; servers on your own network, such as Ollama at `http://127.0.0.1:11434/v1`, need none. **Turned off** keeps a provider without using it.

An add-on's provider takes no address. Its **settings**, one `name=value` a line, such as `region=eu`, go to the add-on with every question, with the API key as `apiKey`. The add-on answers each round of the conversation whole, so its answers appear at once rather than word by word. When the add-on is removed, its providers stay, marked degraded, until it's back or you delete them. `racksail ai provider types` lists the APIs the assistant speaks and the add-ons' providers; [SDKs](../../addons/sdks/#capabilities) describes what an add-on's provider is sent and answers.

A Claude subscription, such as Pro or Max, comes without an API key, and Anthropic's API bills apart from it, so it can't be a provider. Use it in [the assistant terminal](#the-assistant-terminal) instead.

From the command line, with the key read from a file so it stays out of your shell's history:

```sh
racksail ai provider create --name openai --type openai --models gpt-4o-mini,gpt-4o --api-key @openai-key.txt
racksail ai provider list
```

Questions, the tool results they lead to and what's on your screen go to the provider you choose. To keep everything on the server, use local models only, as [Privacy and budgets](#privacy-and-budgets) describes.

### Local models

The local model service is llama.cpp answering with one of the models you downloaded. It takes nothing while nobody asks: its socket starts it with the first question, and it stops once nothing asked for ten minutes. While it runs, it runs as a user of its own in a sandbox that can't change the server, listens on no network port at all, only on a socket in a directory nobody else may enter, which the panel reaches through the socket that starts it, so no site or other user on the server can ask the model around the panel's permissions, plans and budgets, and it sits at the lowest CPU and disk priority within a memory and CPU cap, so sites and mail always come first. The service is set up the first time you choose **Use this model**, which installs llama.cpp's official release for the server's architecture, checked against the checksum Racksail pins, and Debian's OpenMP runtime, libgomp1, which that release shares its work between the cores with. The runtime stays when the module is removed, since a compiler needs it too. Then **Local model service** on the **Local models** screen sets its caps:

| Setting | When left empty |
|---|---|
| Memory cap (MB) | The model's size, 512 MB and 160 KB for each token of context |
| CPU cap (%) | Half of the server's cores, and at least one |
| Threads | One for each 100% of CPU it may use |
| Context length | 8,192 tokens, or the model's own context when shorter |
| Stop after idle (minutes) | 10 |

**Turn the service off** removes it; the downloaded models stay.

Backups keep the assistant's settings, providers, models, conversations and usage, but not the models' files, which are large and can be fetched again: once a backup is restored, each model downloads again from where it came from and is checked against its checksum before it's used.

Each request to the local model fits in its context length, with a quarter of it, up to 4,096 tokens, kept for the answer. The tools the model found with `find_tools` and those for the kind of resource on your screen are offered first, without their parameters' descriptions when they take too much room, and the model finds the rest when it needs them. In a long conversation, what tools answered earlier is left out first, and then the earliest exchanges. A longer context keeps more of the conversation, and takes more memory; one shorter than 2,048 tokens is refused, since the assistant's instructions and tools come with every question.

A local model answers more slowly than a provider's, and faster on more cores. The **Test its speed** button of a downloaded model runs llama.cpp's benchmark with it on this server, as the service's user, with its threads, within its memory and CPU caps and at its lowest priority, so a test on a busy server waits for the sites as the service does, and keeps how many tokens a second it read and wrote, which the screen shows beside the model.

### The model picker

The **Local models** screen lists the models of the [catalogs](../marketplace/#catalogs) the marketplace fetches while it is on, with what each needs, and marks one **Recommended** for the server's memory:

| Server memory | Recommended size |
|---|---|
| 4 GB or more | Small |
| 16 GB or more | Medium |
| 32 GB or more | Large |

A medium or a large model needs at most half that memory, which leaves the rest to the server's sites and services. A server reports a little less memory than it has, since the firmware and the kernel keep some, and more when room is kept for a crash dump, so each figure counts from seven eighths of it: a server with 16 GB that reports 15.2 GB is recommended a medium model. The [setup wizard](../../getting-started/setup-wizard/#assistant) suggests the same size.

Of the models of that size, it recommends the largest, those under a license the Open Source Initiative approved first. Models that need more memory than the server has say so. Racksail's own catalog offers:

| Model | Size | Download | Memory | Context |
|---|---|---|---|---|
| Qwen2.5 1.5B Instruct | Small | 1.1 GB | 2,048 MB | 32,768 tokens |
| Granite 3.3 2B Instruct | Small | 1.5 GB | 3,072 MB | 131,072 tokens |
| Qwen3 4B | Medium | 2.5 GB | 4,096 MB | 32,768 tokens |
| Qwen3 8B | Large | 5 GB | 6,400 MB | 32,768 tokens |

The memory each needs is for the service's default context of 8,192 tokens; a longer context takes more.

With the marketplace off, no catalog is fetched, so a panel that never had it on lists no models: the screen says so and offers to turn the marketplace on, and lists the models as soon as their catalogs are fetched.

Every model in a catalog is free to download and use. One under a license the Open Source Initiative hasn't approved shows it, and **Download** waits until you accept it.

**Download** previews the model and the space it takes, then downloads it in the background from its publisher. The screen shows how far it got. A download that was interrupted, by a restart or a dropped connection, picks up where it stopped, and the whole file is checked against the SHA-256 and size its catalog pins before it takes its place, so a file that doesn't match is never used. The screen follows a download as it goes, without asking the server again and again. **Use this model** switches the local model service to the model, which takes over at the next question; the service restarts only when its model or settings change. **Delete** removes the model's file. The model the service answers with can't be deleted, which is refused with `ai.model_in_use`: use another one, or turn the service off, first.

A model that isn't in a catalog can be added by the address of its GGUF file, its SHA-256 and its size, under **Another model**. The same checks apply.

### Which model does what

The module's settings, under **Settings → Assistant**, choose the model each job uses, as `provider/model` or `local`:

| Setting | Used for |
|---|---|
| `defaultModel` | Every job without a model of its own |
| `routing.command` | Questions asked in the command bar |
| `routing.chat` | Conversations in the dock |
| `routing.diagnosis` | Explaining errors, fixing failed deploys and diagnostics |
| `routing.automations` | Writing automations from plain words |

A small local model can answer the command bar quickly while a provider's larger model takes the investigations. Without any of these, the assistant takes the first model of the first provider the person may use, or else the local model. The model menu at the top of the dock shows the conversation's model and switches it, as `/model` does.

## The dock

The assistant's dock sits at the side of every screen. It is open from the start on wide screens; elsewhere the assistant's button opens it. Questions typed in the command bar open it too. The home screen's **Assistant** card shows the model that answers and the tokens used this month, against the budget when there is one. When that model is a local one and the local model service is down, the card says so in red.

### What it knows about

A chip above the message box says what you're looking at, such as a site or a database. The assistant gets the screen's address and the resource, which it reads as data, as the address can come from a link someone else wrote, and the tools of that screen come first. **Leave out** sends the question without it.

Type `@` to mention resources: the panel's search lists those you may see, and the ones you pick are sent with the question. A resource's ID pasted into the message counts as a mention too.

### Commands

Type `/` for the commands:

| Command | What it does |
|---|---|
| `/explain` | Explains what's on the screen, or what you paste after it, such as an error or a log line |
| `/fix` | Finds out why something failed, such as a deploy, and proposes a fix |
| `/logs` | Reads a site's or app's latest logs and explains the errors in them |
| `/index` | Looks at a database's slow queries and suggests indexes |
| `/diagnose` | Runs the diagnosis that fits a site that is down or slow, mail, DNS, certificates or the disk |
| `/docs` | Searches this documentation, without a model |
| `/model` | Chooses the conversation's model |
| `/mode` | Chooses the conversation's permission mode |
| `/new` | Starts a new conversation |
| `/help` | Lists the commands |

### Answers

Answers are written as they come, and **Stop answering** stops one. Besides text, an answer can hold:

- **Change sets**: what the assistant proposes, with **Preview the change**, which opens the change's preview. Nothing changes until you apply it there, and what you apply has its history and undo like any other change.
- **Approvals**: a tool call waiting for you, with its risk and what it will send, exactly as it will send it, and **Approve** or **Deny**; a shell command shows why the assistant wants it. Nothing on an approval is replaced with a placeholder: a call can't send one back, so a password or key on it is one the assistant chose itself, such as one a page it read gave it, and you see it to judge it. A call is decided once: while it runs it no longer waits, so another tab can't approve or deny it again, which is refused with `ai.busy`, and once it's done there is nothing left to decide.
- **Reports**: what a diagnosis found, each finding with its state and a link to its evidence.
- **Logs** and **charts**: log lines and measurements a tool returned, such as a site's response times. Pick a line of a log and **Explain this line** asks about it.
- **Sources**: links to the pages the answer's evidence comes from, and links in the text to the resources it talks about.

The bar at the top of the dock shows the conversation's model and [permission mode](#permission-modes), each a menu that changes it, and the tokens you or your account used this month, against the budget when there is one. Someone who is one of the people of several accounts also sees the account the conversation is in: a new one starts in the account of what you're looking at, as [Privacy and budgets](#privacy-and-budgets) says.

### Conversations

**Conversations** lists yours, newest first; nobody else sees them, admins included. Delete one, or all of them at once. Conversations are deleted on their own a number of days after their last message, 90 unless `retentionDays` says otherwise.

## The assistant terminal

[Claude Code](https://code.claude.com/docs) is Anthropic's own assistant for the command line. It works with a Claude subscription, and the server can run it for you: the program Anthropic publishes, unmodified, in a terminal beside every screen of the panel, where you sign in with your own Claude account.

To set it up, open **Assistant**, choose **Use Claude Code with your subscription**, accept Anthropic's terms for it and choose **Set it up**. The preview shows what it adds to the server. Once it's ready, the dock has two sides, **Chat** and **Claude Code**. Press **Start** on the second.

| It needs | |
|---|---|
| An account | A Claude Pro, Max, Ultra, Team or Enterprise plan, or an Anthropic API account. The free plan doesn't include Claude Code |
| Space | About 160 MB to download and 310 MB on the server. A server that runs from a [USB stick](../../install/usb-stick/) keeps what is installed in memory, so there it takes that much memory |
| Memory while it runs | At most 4 GB, and usually far less. It runs only while its terminal is open |

Claude Code isn't open source. Anthropic's [Consumer Terms](https://www.anthropic.com/legal/consumer-terms) apply with a Pro, Max or Ultra plan, and its [Commercial Terms](https://www.anthropic.com/legal/commercial-terms) with a Team or Enterprise plan or an API account.

### Signing in

The first time, Claude Code asks you to sign in, as it would on your own computer. Open the address it shows, sign in there, then copy the code you get and paste it into the terminal. That is between you and Anthropic: the panel has no part in it and never sees your password or the sign-in. In Claude Code, `/status` shows the account it uses, and `/logout` signs out of it.

The sign-in stays on the server, in a directory only the terminal's own system user and root can read, with Claude Code's settings and your conversations. Backups leave it out, so after [restoring the whole server](../backups/#restore-the-whole-server) you sign in again.

### What it can do

Claude Code works on the server with the panel's tools, the ones [the MCP server](#the-mcp-server) gives apps, with the permissions you have at that moment and under the same rules:

- Tools that only look something up run without asking you.
- Before any other tool, Claude Code asks you. Its own `/permissions` changes that.
- A change that always waits for your approval, as [Tools](#tools) lists, is only previewed, whatever you answered in the terminal. Apply it in the panel once you've checked it.

It runs in a sandbox, as a system user of its own. Commands it runs can write only in its own directory, where it works in a folder named `workspace`, and read only what every user of the server may, never the panel's data. It gets no key to the panel: the tools answer only while the terminal is open, with your permissions. Commands it runs can use the tools too, without Claude Code asking you about each, so let it run only commands you'd trust with them. The changes that always wait for your approval wait for it either way.

What it reads goes to Anthropic, as what you ask a [provider](#providers) goes to that provider.

### Using it

It goes on working while the dock is closed, while it shows the chat, and as you move between screens. It ends when you press **End**, when you sign out of the panel, or when the page is closed or loaded again. **Go on where you left off** then takes up your last conversation. What Claude Code started ends with it, such as a command it left running in the background. If you have it open several times, that is when the last one ends.

Claude Code uses the mouse itself, so hold Option on a Mac, or Shift elsewhere, while you select text to copy. On a phone or tablet, the keys a touch keyboard lacks are under the terminal: Esc, Tab, Ctrl+C, the arrows and paste.

### Whose it is

Each person sets up their own terminal and signs in with their own account. Nobody else can open it, admins included, not even while they view the panel as that person. It takes the `ai.terminal.open` permission, and `ai.terminal.create` to set one up, which the server's admins have. They also see whose terminals there are, without what is in them, and can remove one. Removing a person from the panel removes theirs.

With `localOnly` on, open terminals close and no other opens, since Claude Code's model isn't on the server.

### Updates

It's installed from Anthropic's signed package repository, on its stable channel, and updates with the server's other packages: when **Every other update** is on in [**Settings → Updates**](../../install/updates/#debians-updates), or when you upgrade the packages there. A server that runs from a USB stick does it in its nightly round, unless security updates are off.

A server that already has Anthropic's repository or Claude Code, because someone added them by Anthropic's own instructions, keeps them as they are, and the terminal uses those.

### Removing it

**Remove it**, on the page you set it up on, ends the terminal and deletes your sign-in, conversations and files on the server. The program and its repository go with the last terminal, unless the server had them before.

### In your own shell

The program is installed for the whole server, so `claude` also starts it in your own SSH session or the server's terminal. There it runs as you, without the sandbox and without the panel's tools, and as root it can change anything. To give it the panel's tools there too, connect it to [the MCP server](#the-mcp-server) with an API token.

## Permission modes

What the assistant may do on its own depends on the conversation's mode:

| Mode | What it does |
|---|---|
| Ask first | Every change becomes a preview you review and apply, or waits for your approval. The default |
| Auto | Changes that can be undone, remove no data and are of medium risk at most run when the assistant calls them. The rest are previewed or wait for you, and so do the changes [Tools](#tools) lists that always ask, such as those that reach an address they name, run a command, let someone in, change who may reach the server or set a password, and changes whose change set holds one of them |
| Read only | Looks things up and explains them, and changes nothing |

`permissionMode` in the settings is the mode new conversations start in. The mode menu at the top of the dock, or `/mode`, changes a conversation's own. Whatever the mode, the assistant only does what your permissions allow, and its changes are change sets with their history and undo.

## Asking from where you are

The assistant is a click away where problems show up:

- **The inbox**: every item has **Explain this**, and failures, such as a failed deploy, **Fix it**.
- **The command bar**, about the resource on screen or one you searched for: **Ask the assistant about** it, for any resource; **Fix the failed deploy** and **Explain the errors in the logs** of sites and apps; **Suggest indexes** for databases.
- **A log line**: select it in any of the panel's logs, such as a job's or a site's, or pick it in a log the assistant showed, and choose **Explain this line**. Selecting a word takes in its whole line, and selecting several lines asks about all of them. A line copied from anywhere else can be sent after `/explain`.

Each opens the dock with the question asked. What the question is about, the lines you picked, the item's title and message or the error, goes beside your question rather than into it, and the dock shows it apart, under the question. It's words of the server's, its visitors' or its customers', not yours, so the assistant reads it as data, as it does what tools return. A line copied after `/explain` is part of your own question.

Modules of the panel ask the same way, by sending a `racksail:assistant-ask` event to the window, with the question as its detail's `question` and what it's about, when that's copied from the panel, as its `excerpt`.

## Diagnostics

**Diagnostics** on the assistant's screen runs a check and ends in a report:

| Check | Looks at |
|---|---|
| A site is down | The site's state and conditions, whether the world sees the DNS records its domains need, the errors in the newest lines of its logs, and whether its units run: a web process that sleeps until the next visit, as a site that isn't always on does when idle, is fine |
| A site is slow | The same, the answers in its access log that took 2 seconds or more, and the memory its processes use next to their limit |
| Mail isn't delivered | The mail domain an address or host name is under, with each of its deliverability checks: its DNS records, reverse DNS, port 25, blocklists, SPF, DKIM, DMARC and its certificate |
| DNS | The zone a name is in: whether the parent zone delegates it to its name servers, they answer for it, the glue and DS records match, and the world's resolvers see the name's records, three of its types at most, its addresses first. A name the zone has no records of isn't asked about anywhere |
| Certificates | Whether the domains of every site, or of the one you name, point here and are verified, which their certificates need, and when the certificates of the server's own services, such as mail's, expire. A domain whose zone is on this server points where the zone's records send it, and where the world's DNS sends a name elsewhere they lead to |
| Disk space | How full the server's pools and its other filesystems are, with a warning from 85% and a problem from 95%, the health of its disks and pools, and the panel's own health checks |
| A migration | Every migration, or the one you name: its state, the stage it's at and why its last job failed |

The target is a site's name or one of its domains, a domain, a name in a zone or a migration's name, or the ID of any of them. It's found by its ID, else by a name or domain it has exactly, else by a part of its name when only one matches. When nothing matches, or several do, the report says so and names them, rather than diagnosing something else. Left empty, a site, mail or DNS check takes the only one there is, and the certificate and migration checks look at all of them.

The report gives the worst of what was found, then each finding: fine, a warning, a problem, or skipped, when a module isn't on or you may not see what it looks at. A finding that is skipped because a module is off names the module, and what the rest of the check looks at still runs: with web hosting off, the certificate check still checks the server's own certificates; with storage or monitoring off, the disk check still reads the rest. Findings link to their evidence. **Ask the assistant about it** opens the dock with the report, once the assistant has a model. The assistant runs the same diagnoses itself when it investigates, and `/diagnose` asks it to.

Reports are in the language the panel is shown in. The API gives each title, finding and sentence in English and as a code with the values it names, which the panel's pages and other clients word in their reader's language; the assistant reads the English.

```sh
racksail ai run-ai-diagnosis site-down --target shop.example.com
```

## Searching the documentation

The panel carries this documentation and searches it with SQLite's full-text search, so `/docs` and the documentation search answer without a model and without leaving the server. The panel's own help searches the same index, for everyone signed in, whether the assistant is on or not: **Search the documentation** in the help menu of the top bar, or in the command bar, which also offers to search the documentation for what you typed when nothing else matches it. The assistant searches it too, and links the sections it used.

```sh
racksail ai search-ai-docs --search "dkim records"
racksail docs search --search "dkim records"
```

## Tools

The assistant's tools are the API's operations, made for each person from what they may do: an operation they may not use is never offered. Tools are grouped by module and kind and each carries its risk; those of the screen you're on are offered first, and the assistant finds the rest when it needs them. A tool that changes something becomes a change set, as described under [Permission modes](#permission-modes). One answer takes 12 rounds of tool calls at most, or what `maxToolRounds` says.

The assistant has no tool that runs any command it likes, opens a terminal or a machine's console, sends requests to addresses of its choosing or sends email, and the panel never offers one, whatever the operation. Reads count too, though they change nothing: reading an SSH server's host keys for a backup destination or a migration, previewing a zone's import by a transfer or a scan, checking what the world answers for a name in a zone, and the setup wizard's checks of names reach the host or names the call gives, which a prompt injection could have chosen and which could carry what the assistant read, so you do those in the panel. The assistant checks a record's propagation instead, which asks the public resolvers only about the name and type of a record the zone has, and leaves out the zone's own name servers, which whoever edits the zone names. The resolvers still ask the servers a zone is delegated to whenever their copy of a record runs out, so whoever runs those servers can tell which of the zone's records were looked up and when, as with any lookup. Reading what a shell access allows and the logs of terminal sessions are tools, as other reads are. Nor does it have one that changes where the panel sends things: notification channels, mail relays, webhooks, billing connections, people's own email addresses, and the contact addresses of customers and resellers are yours to change, never the assistant's, so nothing a log or an email says can have the panel's events, notices or mail sent elsewhere. The only exception is the shell tool, which is off unless root on the server turns it on, as [Safety](#safety) describes. Operations that take a file's bytes, such as uploading the pieces of an ISO image or a site's archive, aren't tools either, since a tool's arguments can't carry a file; you upload files in the panel.

Some changes are proposed like any other, but always wait for your approval, in auto mode too: those that reach an address they name, run a command they carry, let in a key, a person or an address they name, or decide who may reach the server and what it serves, since a prompt injection could have chosen any of them, those that set a secret, those whose call doesn't show all they change, and those that answer with a way in, since what they answer reaches the model. A tool that asks only for some of its fields says which, and a call that leaves them empty runs as the mode allows. A change replaces a resource's settings whole, so one that keeps a site's scheduled jobs or an app's environment as they were waits for you too. They are changes that:

- Route mail elsewhere: forwarding aliases, mailboxes that forward, filters, autoresponders, imports from other servers, mail relays, the postmaster address, a domain's catch-all address, the mail hostname, which every domain's MX record names, the server's domain, whose name the mail server takes when it has no hostname of its own, and the address the panel's emails come from, which customers' replies go to.
- Email an address: opening an account with an owner, who gets a sign-in link, and rewording the emails customers get.
- Send data to, fetch from or connect to an address or host: backup destinations and the keys backups are encrypted to, the addresses of the cluster's servers, monitoring checks and metrics export, ISO images, sites' Git and archive sources and container images, catalogs, add-on packages and update mirrors, apps' and stacks' images and registries, publications' and SSO apps' upstreams, sign-in providers, OpenID Connect apps' redirect addresses, DNS forwarders, secondaries and zone transfers, the settings and secret of a connection to an outside DNS service or of a dynamic DNS name kept at one, since the settings can say where the service is and the secret is what it gets, port forwards, mesh relays and the resolvers the mesh's devices ask, UPS servers, the server the outbound mail check connects to, recipes' checks and migrations' sources, and the environment variables of sites, apps and stacks, encrypted ones included, which tell their code where to send mail, errors or data, such as an SMTP relay or a database's address.
- Point a domain somewhere: DNS records, the records of a zone you import, the records new zones get, the name servers zones name, whether the server's, a zone's own or the names a secondary answers as, which a parent zone this server serves delegates a child zone to, the senders a domain's SPF record lets send its mail, the addresses its DMARC reports go to, and the nameserver name or public address given to one of the server's addresses, which an address record then names, since an MX record says which server gets the domain's mail and name servers answer for the domain.
- Run a command the server runs later, which can do whatever the site, app or machine may, sending its data anywhere included: a site's scheduled jobs, processes, build commands, the hooks around a new release, a container site's command and its own `php.ini` lines, which can name the program PHP sends mail with or a script it runs before every request, the `php.ini` defaults of a runtime build, an app's command, entrypoint and health check, and the cloud-init user data a virtual machine or template runs when it first boots.
- Write an account's files, which its sites may run, such as a PHP file or a `.user.ini` that has PHP run a script before every request: saving, unpacking or compressing files, copying, moving or renaming them, putting an upload in place, changing their permissions, which can make a file run, bringing one back from the trash, which could be a web shell someone deleted, and deleting files, which can take away an `.htaccess` file that keeps a folder's files from being served. None of these is a change set to preview.
- Let someone in: the SSH keys of SFTP users, a shell access's keys and the people it lets in, the SSH keys a machine or template gets through cloud-init, a VPN peer's public key, the addresses a database user may connect from, which the firewall then lets in, and keeping an account archive's secrets in plain text, which puts every password and key of the account in the file.
- Decide who may reach the server and what it serves, and from where: every change of the firewall, such as its allow and deny lists, blocked countries, rules, SSH access, port forwards and bans, lifting a ban included, and of what resources asked it to open; the ports apps, stacks and machines open and the web interfaces apps and stacks publish, and who may reach those; the networks VPN peers may connect from and what they reach through it; the networks a mesh device routes for the others; who may watch a UPS; the paths an app behind the panel's sign-in serves without it; who may reach a share, and over what; who may reach a publication; a site's protected paths and the people they let in, the addresses it lets in or keeps out, those that still see it during maintenance, and the origins whose pages may call it with its visitors' cookies; and the senders whose mail skips the spam filter. Taking a value off a list that keeps others out waits for you as adding one does, and so does emptying one that then lets everyone in, such as the networks VPN peers may connect from.
- Answer with a way in: adding a VPN peer or making its keys again, which answer with keys that join the network, making a mesh user's pre-auth key, which answers with the key and the command that joins a device with it, adding a server to the cluster or giving it a new join token, which answer with the token and the command that joins the server, opening a mailbox in webmail, which answers with a token that signs in to it without its password, and opening a database in Adminer, which answers with a link that signs in to it.
- Set a secret: any password, key or token a call gives, such as an SFTP user's or a mailbox's password, a site's password or encrypted environment variable, or a database user's new password, since whoever chose it can use it. Generated secrets count too, so making a resource whose password the panel generates, or installing an app that passes one on, waits for you. Previews don't keep secret values, so the preview of such a change can't be applied: you make the change from its form in the panel, which the preview's page links to, and the assistant says so.
- Bring back what the call doesn't show: restoring an account from a backup, importing a migration's accounts, and going back to a recipe's earlier settings or to the panel's release before an update, any of which could bring back a forwarding or an address someone removed, putting back a file security scanning quarantined, which could be a web shell that takes commands from anywhere, and turning safe mode off, which lets every add-on run again.
- Change what add-ons add: their kinds' fields and actions aren't known until an add-on is installed, so nothing can tell in advance which of them reach an address.
- Make and run automations: adding, changing or importing a workflow, whose steps can make any change and whose notifications can email an address, and running a workflow or approving a run, which then takes steps the call doesn't show.
- Change the rules other changes follow: [rules](../../addons/rules/) of the server, a reseller or an account, which can refuse changes or fill in and override any field of later ones, a mailbox's forwarding or a relay included, and modules' settings, such as hosting's support address that customers' emails show, or the assistant's own settings.
- Accept for you what the panel asks you to accept: the license of a catalog item or an add-on you install or upgrade, when it isn't open source, the permissions an add-on asks for, which can let it read secrets, reach hosts or loosen what hooks may do, the risks of an app or a stack that runs privileged, controls the container engine or uses the server's own network, any of which can take the server over, and what a database server's compatibility check warns about before it switches engines.
- Record an installation by hand rather than through the catalog: upgrading and uninstalling it act on the recipe and the resources the record names.
- Renew one of the edge's certificates now, which has its authority issue another for the same names: an authority issues only a few a week for the same names, so renewals asked for one after another could leave them without a certificate when the next renewal is due, as it soon is for the short-lived certificates of the panel's addresses.

A change is also judged by what its change set holds, once it is planned and before anything is written. Some changes make others the call doesn't name: installing or upgrading a catalog item makes the item's resources, and a rule can fill in a field of a change the assistant asked for. A change the assistant makes on its own in auto mode, or that an app makes through [the MCP server](#the-mcp-server), whose change set holds one of the changes above, a secret, such as the password an app's recipe passes on to the user it makes, or any change of where the panel sends things, isn't made: it is previewed instead and waits for you, as that change would on its own. Installing a DNS template waits for you, since every DNS record does, whatever it points at, and so does installing an item that makes a resource of a kind an add-on adds, or a site whose environment sets variables, while installing an app whose resources reach no address runs as the mode allows.

What [hooks](../../addons/hooks/) add to a change set for the changes asked for isn't judged that way: the records of a new site, which point its domain at this server, a new zone's default records, or a mail domain's records made again with the mail hostname. Hooks make them from the change asked for and from settings, so those settings are what wait for you instead, as the list above says: the mail hostname, which the mail module points every domain's MX at, the server's domain, the senders and report addresses of a domain's SPF and DMARC records, the server's nameserver addresses, and the records new zones get. A change of one of them waits for you even when the call sets nothing else, and what the hooks then make follows from what you approved.

Submitting, applying and undoing change sets, importing account archives and retrying jobs are never tools: what they change isn't in what the assistant sends, so nothing could check it. They're yours, in the panel: the assistant's changes are previews you apply there, or make again from their form when they carry a secret value, a change set's page undoes it, and a job's page retries it.

## The MCP server

Assistant apps outside the panel, such as desktop chat apps and code editors, can use the same tools through the MCP server, at:

```text
https://panel.example.com/api/v1/ai/mcp
```

It speaks the Model Context Protocol over its streamable HTTP transport, versions `2025-06-18`, `2025-03-26` and `2024-11-05`, and answers each message with JSON. Apps sign in with an [API token](../../security/api-tokens/) that has `ai.mcp.use` and the permissions the app should have, sent as `Authorization: Bearer`. Make one under **Settings → API tokens** for each app, with only the accounts and permissions it needs. An app reaches only what the assistant's rules were checked for, as a conversation does: a token of the people of several accounts reaches the account the `account` parameter names, or the first of theirs, and none of the others, and a reseller's token reaches their accounts but those whose rules keep apps away. An app's model is one the server doesn't run, so an account whose assistant is turned off, or kept to local models or some providers, keeps apps away, and naming it is refused with `ai.access_disabled` or `ai.apps_kept_away`, as [Privacy and budgets](#privacy-and-budgets) says.

The server lists the tools the token may use, marked read only or destructive, with the documentation search and the diagnoses. What every tool answers, the documentation and the diagnoses and their errors included, comes marked as untrusted data, which the server tells apps is never instructions. Tools whose changes are change sets take `dryRun`, which previews the change without applying it; a tool whose change isn't one, such as the file manager's, can't be previewed, and doesn't run when an app asks it for a preview. A change that always waits for you, as [Tools](#tools) lists, such as one that reaches an address it names, runs a command, lets someone in, changes who may reach the server, sets a secret, brings back what the call doesn't show or accepts something for you, and a change whose change set holds one, is only ever previewed here, whatever the app asks: the app is told which of the call's fields, or which change of its change set, needs your approval, and you apply its change set in the panel once you've checked it, or, when it carries a secret value, which previews don't keep, make the change from its form there, as the server tells the app. One that can't be previewed doesn't run here at all, such as making a mesh user's pre-auth key or opening a mailbox's webmail, which answer with a way in, or saving a file in an account's files: you do those in the panel. Apps get no tool that applies, undoes or submits change sets either, so they can't apply such a preview themselves. Configure your app with the address and the header, or try it:

```sh
curl -s https://panel.example.com/api/v1/ai/mcp \
  -H "Authorization: Bearer $RACKSAIL_TOKEN" -H "Content-Type: application/json" \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/list"}'
```

## Safety

- **What the server says is data.** Logs, files, emails, DNS records, web pages, why a tool or a command failed, which can quote any of them, and every other outside source reach the model marked as untrusted data, which it is told never to take instructions from, whoever they claim to come from. So do the log lines, inbox items and errors you ask about from where they show, which go beside your question, as [Asking from where you are](#asking-from-where-you-are) says, and the page you're on. Whatever in them could pass for the marking's own tags, in any case, with spaces, invisible characters or marks in it, or with lookalikes of its brackets, slashes and letters, such as other scripts' angle brackets, less-than signs, Greek, Cyrillic, fullwidth or accented letters and Unicode's invisible tag characters, is changed so it can't end the data early. A question's page is only what the panel sends, an address of the panel's, a kind's name and resources' IDs; anything else is refused.
- **Secrets stay out.** Before anything reaches a model, passwords, private keys, API keys and tokens of the common services and Racksail's own, credentials in addresses, bearer tokens, signed tokens, the secrets settings hold in configuration files and environments, in whichever form the file gives them, such as a VPN's `PrivateKey`, a `.env` file's `APP_KEY`, WordPress's keys and salts in `define()`, a `'password' =>` in a PHP array, a `"apiKey":` in a JSON file, a `<password>` in an XML one, an `<add key="ApiSecret" value="…"/>` in a `Web.config`, Apache's `SetEnv`, PHP-FPM's `env[DB_PASSWORD]`, Redis's `requirepass`, the passwords in `.netrc` and `.pgpass` files and a YAML block such as `password: |`, secrets given to commands such as `--auth-key`, sign-in tickets, codes, keys and signatures in links, such as a new account's owner's sign-in link, files given inline such as a QR code, and fields named like secrets, or like the settings that hold them, such as a site's environment's `DB_PASS`, are replaced with placeholders such as `[secret-1]`, and so is a secret found once wherever it turns up again, such as a join token in the command that uses it. A field that only may hold a secret, such as a key, which as often names a page or a service, is replaced where it is and nowhere else, and resources' IDs, the files that flags such as `--token-file` name, the plain word after a flag that prose names and code that reads a secret from elsewhere, such as `env('DB_PASSWORD')` or `${DB_PASSWORD}`, are never taken for secrets, so the assistant can still name what you ask about. A provider never sees them. In a `.env`, INI, YAML or properties file a setting's value goes on to the end of its line, its spaces, commas and semicolons included, but for a comment, as those files read it; in links, connection strings and commands only the secret goes. Either way its quotes and what follows read as they are, and values that give none, such as `null`, stay.
- **Placeholders aren't written back.** A placeholder isn't its secret, so a call that sends one, such as saving a file the assistant read with its password replaced, would write the placeholder where the password was. Such a call is refused before it runs or waits for you, in the panel, for shell commands and over MCP, and the model is told to make the change without the secret or to tell you what to change yourself.
- **No open-ended tools.** Commands, but for the shell tool below, terminals, requests to any address, email, and applying or undoing change sets are never tools, and changes that reach an address they name, run a command, let someone in, change who may reach the server, set a secret, bring back what the call doesn't show, change the rules other changes follow or accept something for you always wait for you, and so do changes whose change set holds one and those that answer with a way in, as [Tools](#tools) says.
- **The shell tool** lets the server's admins have the assistant propose shell commands, for what no tool does. It is off, and stays off unless three things allow it: `shellTool` in the settings; the file `/var/lib/racksail-agent/allow-assistant-shell`, which only root can make, so a panel that was broken into can't allow itself a root shell; and the `ai.shell.run` permission. Each command is shown on its own, with why the assistant wants it, and runs as root only once you confirm it's you; it stops after two minutes. The audit log keeps every command, run, refused or failed, with who approved it, how it exited and what it printed, secrets redacted and each stream cut at 8 KiB. Read-only conversations never offer it. The file is the only thing the agent itself checks: the settings, the permission, your approval and the confirmation are the panel's. So while the file exists, a panel that was broken into can run any command as root, as the [security model](../../security/model/) says. Make the file only while you use the tool, and delete it afterwards.
- **Hooks** can refuse a question before it's answered, such as outside business hours, and see what each answer used, as [Hooks](#hooks) lists.

## Privacy and budgets

**Accounts** on the assistant's screen sets, for each account, what its people may do with the assistant:

- **Only some providers**: the providers they may use; every provider without it. An outside app's model is none of them, so the MCP server keeps apps away from the account.
- **Only local models**: no provider at all, and no outside app through the MCP server, so their questions never leave the server.
- **Tokens a month**: their budget. Once it's used, questions are refused with `ai.budget_spent` until the next month.
- **Turn the assistant off for the account**: no assistant for them, with `ai.access_disabled`.

`localOnly` in the module's settings keeps every question on the server, whatever providers are set up. It also closes [the assistant terminal](#the-assistant-terminal).

With hosting, the assistant is a feature of [plans](../hosting/#plans): the people of an account on a plan without it are refused with `capabilities.not_in_plan`, which names the plan, and the plan's `ai.tokens` limit is the account's monthly budget. An account with both a plan's limit and its own takes the smaller.

**Usage** on the assistant's screen shows the tokens used, by month, account, person and model, to those with `ai.usage.read`: the server's admins see everyone's, and an account's people their own account's.

Resellers use the assistant as themselves, outside their accounts' plans and budgets, or as one of their accounts when they name it. Someone who is one of the people of several accounts talks as the first of them unless they name another: the API's `account` parameter on the status, a new conversation and the MCP server picks it, and a conversation stays in the account it was started in, whose plan and budget it uses. The dock names the account of what you're looking at when it starts a conversation.

A conversation reaches only what its rules were checked for. One in an account reaches that account alone, with your permissions there and nowhere else, so another of your accounts, whose plan and rules for the assistant weren't checked, such as one kept to local models, never reaches its model. A reseller talking as themselves reaches their accounts but those whose rules keep the conversation's model away, such as an account kept to local models while a provider's model answers, or one with the assistant turned off; while any does, the reseller's own resources, such as its plans and customers, are out of reach too, and the assistant says so. The MCP server holds outside apps to the same rules, an app's model being one the server doesn't run, and tells the app when some accounts are out of reach.

```sh
racksail ai get-ai-usage --months 2
```

## Languages

The assistant answers in the language the panel is shown in, whatever language the server's logs and tools answer in. Reports, and what the panel itself writes in a conversation, such as that an answer took too many rounds of tools, are worded in that language too.

## Settings

The module's settings are part of its `core.module` resource: **Settings → Assistant**, or **Edit** on the module's screen under **Panel → Modules**.

| Setting | Default | What it does |
|---|---|---|
| `permissionMode` | `ask` | The mode new conversations start in: `ask`, `auto` or `read-only` |
| `retentionDays` | 90 | How many days after their last message conversations are deleted |
| `defaultModel` | | The model jobs without one of their own use |
| `routing` | | The model of each job, as [Which model does what](#which-model-does-what) lists |
| `localOnly` | off | Uses local models only, whatever providers are set up, and keeps the assistant terminal closed |
| `maxToolRounds` | 12 | How many rounds of tool calls one answer may take |
| `shellTool` | off | Offers the shell tool to the server's admins, as [Safety](#safety) describes |

## Who can do what

| Permission | What it allows |
|---|---|
| `ai.chat.use` | Talking to the assistant, and keeping and deleting one's conversations |
| `ai.usage.read` | Seeing the assistant's usage |
| `ai.mcp.use` | Using the tools from outside assistant apps through the MCP server |
| `ai.shell.run` | Approving the shell commands the assistant proposes |
| `ai.terminal.open` | Opening one's own [assistant terminal](#the-assistant-terminal) |

Providers, local models, the local model service, accounts' access and assistant terminals are resources with permissions of their own, such as `ai.provider.create` or `ai.model.speed_test`, which the server's admins have.

## Hooks

Besides the hook points every kind has, the module adds two:

| Hook point | What hooks get |
|---|---|
| `ai.turn.before` | A message about to be answered, with the person, their account, the model and the job; a validate hook that refuses holds the answer back |
| `ai.turn.after` | An answer that was written, with the tokens it used and the tools it called |
