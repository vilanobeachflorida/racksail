<?php

declare(strict_types=1);

/*
 * Racksail server manager for FOSSBilling.
 *
 * Copy this file to src/library/Server/Manager/Racksail.php in FOSSBilling,
 * then add the Racksail server under System, Hosting plans and servers. It
 * opens, suspends, unsuspends, terminates and moves accounts between plans
 * through Racksail's provisioning API, signed in with an API token.
 *
 * Copyright (C) the Racksail contributors
 * SPDX-License-Identifier: AGPL-3.0-or-later
 */

class Server_Manager_Racksail extends Server_Manager
{
    /** The provisioning API: opening an account. */
    public const PATH_PROVISION = '/api/v1/hosting/provisioning/accounts';

    /** The provisioning API: one account, by its short name, to read or change. */
    public const PATH_ACCOUNT = '/api/v1/hosting/provisioning/accounts/{ref}';

    /** Setting the password of the account's owner, who signs in to the panel. */
    public const PATH_PASSWORD = '/api/v1/core/users/{id}/password';

    /** What the hosting business looks like, which tells the connection works. */
    public const PATH_OVERVIEW = '/api/v1/hosting/overview';

    /** The panel's port when the server's settings leave it out. */
    private const DEFAULT_PORT = 8443;

    /** How long one request to the panel may take, in seconds. */
    private const TIMEOUT = 60;

    /** How many times a request is sent again while the panel is busy with it. */
    private const RETRIES = 5;

    /** The shortest password FOSSBilling makes for new accounts, which Racksail accepts. */
    private const MIN_PASSWORD_LENGTH = 14;

    /** What Racksail calls this billing system in the accounts it opens. */
    private const SYSTEM = 'fossbilling';

    /** The code of the last error the panel answered with. */
    private string $lastCode = '';

    /** @return array<string, mixed> */
    public static function getForm(): array
    {
        return [
            'label' => 'Racksail',
            'form' => [
                'credentials' => [
                    'fields' => [
                        [
                            'name' => 'accesshash',
                            'type' => 'text',
                            'label' => 'API token',
                            'placeholder' => 'A Racksail API token that may open and change hosting accounts',
                            'required' => true,
                            'secret' => true,
                        ],
                    ],
                ],
            ],
        ];
    }

    /** @return list<string> */
    public static function getSecretFields(): array
    {
        return ['accesshash'];
    }

    protected function init(): void
    {
        if ($this->host() === '') {
            throw new Server_Exception('The Racksail server needs its hostname. Set it in the server settings.');
        }
        if (trim((string) ($this->_config['accesshash'] ?? '')) === '') {
            throw new Server_Exception('The Racksail server needs an API token. Make one in the panel, under your profile, and set it in the server settings.');
        }
    }

    /**
     * A short name for a new account, as Racksail takes them: lowercase
     * letters and digits, starting with a letter, at most 16 characters.
     */
    public function generateUsername(string $domain): string
    {
        $prefix = (string) ($this->_config['config']['userprefix'] ?? '');
        $base = self::slugOf($prefix . preg_replace('/\.[^.]*$/', '', $domain));

        return substr($base, 0, 12) . random_int(10, 99);
    }

    public function getPasswordLength(): int
    {
        return max(self::MIN_PASSWORD_LENGTH, parent::getPasswordLength());
    }

    /**
     * The short name Racksail knows an account by, made from the username
     * FOSSBilling has for it, so every call finds the same account.
     */
    public static function slugOf(string $username): string
    {
        $slug = preg_replace('/[^a-z0-9]/', '', strtolower($username)) ?? '';
        if (!preg_match('/^[a-z]/', $slug)) {
            $slug = 'u' . $slug;
        }

        return substr(str_pad($slug, 3, '0'), 0, 16);
    }

    /**
     * The Racksail plan a hosting plan stands for: its custom value
     * racksail_plan, the plan's code or ID, or else the code its name makes,
     * so Business Pro is the plan business-pro.
     */
    public static function planOf(Server_Package $package): string
    {
        $named = trim((string) $package->getCustomValue('racksail_plan'));
        if ($named !== '') {
            return $named;
        }
        $code = trim(preg_replace('/[^a-z0-9]+/', '-', strtolower((string) $package->getName())) ?? '', '-');
        if ($code === '') {
            throw new Server_Exception('The hosting plan has no name to find its Racksail plan by. Give it a custom value racksail_plan with the plan\'s code.');
        }

        return substr($code, 0, 48);
    }

    public function getLoginUrl(?Server_Account $account = null): string
    {
        if ($account !== null) {
            try {
                $found = $this->call('GET', $this->path(self::PATH_ACCOUNT, self::slugOf((string) $account->getUsername())));
                if (is_string($found['panelUrl'] ?? null) && $found['panelUrl'] !== '') {
                    return $found['panelUrl'];
                }
            } catch (Server_Exception $e) {
                // The panel's own address still takes its people to sign in.
                $this->getLog()->warning('Racksail: ' . $e->getMessage());
            }
        }

        return $this->baseUrl() . '/';
    }

    public function getResellerLoginUrl(?Server_Account $account = null): string
    {
        return $this->getLoginUrl($account);
    }

    public function testConnection(): bool
    {
        $this->call('GET', self::PATH_OVERVIEW);

        return true;
    }

    public function synchronizeAccount(Server_Account $account): Server_Account
    {
        $found = $this->call('GET', $this->path(self::PATH_ACCOUNT, self::slugOf((string) $account->getUsername())));
        $synced = clone $account;
        $synced->setSuspended(($found['state'] ?? 'active') !== 'active');

        return $synced;
    }

    public function createAccount(Server_Account $account): bool
    {
        if ($account->getReseller()) {
            throw new Server_Exception('Racksail resellers are added in the panel by its admins. To sell reseller hosting, add a Racksail server with the reseller\'s own API token.');
        }
        $slug = self::slugOf((string) $account->getUsername());
        $client = $account->getClient();
        $fullName = trim((string) $client?->getFullName());
        $email = trim((string) $client?->getEmail());
        $name = trim((string) $client?->getCompany());
        if ($name === '') {
            $name = $fullName !== '' ? $fullName : (trim((string) $account->getDomain()) ?: $slug);
        }
        $input = [
            'slug' => $slug,
            'name' => mb_substr($name, 0, 128),
            'plan' => self::planOf($account->getPackage()),
            'billing' => self::present([
                'system' => self::SYSTEM,
                'service' => (string) $account->getUsername(),
                'customer' => $client?->getId() !== null ? (string) $client->getId() : '',
            ]),
            'owner' => self::present([
                'username' => $slug,
                'name' => mb_substr($fullName, 0, 128),
                'email' => $email,
            ]),
            // FOSSBilling sends its own email with the account's sign-in.
            'noWelcome' => !self::truthy($this->_config['config']['racksail_welcome'] ?? false),
        ];
        if ($email !== '') {
            $input['contact'] = self::present(['email' => $email, 'name' => mb_substr($fullName, 0, 128)]);
        }
        $domain = trim((string) $account->getDomain());
        if ($domain !== '') {
            $input['note'] = 'Ordered in FOSSBilling for ' . $domain . '.';
        }
        $password = (string) $account->getPassword();
        $opened = $this->call('POST', self::PATH_PROVISION, $input, [
            // A retry of the same order finds the account it opened. The
            // key names the order by who placed it, its user name and its
            // plan, and nothing secret, since the panel keeps it.
            'Idempotency-Key' => 'fossbilling-' . substr(hash('sha256', implode("\0", [
                self::SYSTEM, $input['billing']['customer'] ?? '', $slug, $input['plan'],
            ])), 0, 40),
        ]);
        $owner = (string) ($opened['owner'] ?? '');
        if ($owner !== '' && $password !== '') {
            $this->call('PUT', $this->path(self::PATH_PASSWORD, $owner), ['password' => $password]);
        }
        $this->getLog()->info('Racksail opened the account ' . $slug . ' on the plan ' . $input['plan'] . '.');

        return true;
    }

    public function suspendAccount(Server_Account $account): bool
    {
        return $this->change($account, ['action' => 'suspend', 'reason' => 'billing'], 'suspended');
    }

    public function unsuspendAccount(Server_Account $account): bool
    {
        return $this->change($account, ['action' => 'unsuspend'], 'active');
    }

    public function cancelAccount(Server_Account $account): bool
    {
        $change = ['action' => 'terminate'];
        $days = $this->_config['config']['retention_days'] ?? null;
        if (is_numeric($days)) {
            $change['retentionDays'] = (int) $days;
        }

        return $this->change($account, $change, 'terminated');
    }

    public function changeAccountPackage(Server_Account $account, Server_Package $package): bool
    {
        return $this->change($account, ['action' => 'change_plan', 'plan' => self::planOf($package)], null);
    }

    public function changeAccountPassword(Server_Account $account, string $newPassword): bool
    {
        $slug = self::slugOf((string) $account->getUsername());
        $found = $this->call('GET', $this->path(self::PATH_ACCOUNT, $slug));
        $owners = is_array($found['owners'] ?? null) ? $found['owners'] : [];
        $owner = null;
        foreach ($owners as $candidate) {
            if (is_array($candidate) && ($candidate['username'] ?? '') === $slug) {
                $owner = $candidate;

                break;
            }
        }
        $owner ??= $owners[0] ?? null;
        if (!is_array($owner) || !isset($owner['id'])) {
            throw new Server_Exception('The Racksail account :slug has no owner whose password could be set.', [':slug' => $slug]);
        }
        $this->call('PUT', $this->path(self::PATH_PASSWORD, (string) $owner['id']), ['password' => $newPassword]);

        return true;
    }

    public function changeAccountUsername(Server_Account $account, string $newUsername): bool
    {
        throw new Server_Exception('A Racksail account keeps its short name for good: it names the account\'s files and services.');
    }

    public function changeAccountDomain(Server_Account $account, string $newDomain): bool
    {
        // Racksail accounts aren't tied to one domain: their people add
        // and change sites in the panel.
        $this->getLog()->info('Racksail: the account ' . self::slugOf((string) $account->getUsername()) . ' now stands for ' . $newDomain . ' in FOSSBilling; its sites are changed in the panel.');

        return true;
    }

    public function changeAccountIp(Server_Account $account, string $newIp): bool
    {
        throw new Server_Exception('Racksail gives accounts addresses of their own through their plan. Move the account to a plan with a dedicated IP instead.');
    }

    /**
     * Changes an account through the provisioning API. A change the
     * account already shows, such as suspending a suspended account, is
     * done already.
     *
     * @param array<string, mixed> $change
     */
    private function change(Server_Account $account, array $change, ?string $state): bool
    {
        $slug = self::slugOf((string) $account->getUsername());
        try {
            $this->call('POST', $this->path(self::PATH_ACCOUNT, $slug), $change);
        } catch (Server_Exception $e) {
            if ($state === null || !in_array($this->lastCode, ['hosting.wrong_state', 'core.not_found'], true)) {
                throw $e;
            }
            if ($this->lastCode === 'core.not_found') {
                // A terminated account whose data retention ended is gone.
                if ($state === 'terminated') {
                    return true;
                }

                throw $e;
            }
            $found = $this->call('GET', $this->path(self::PATH_ACCOUNT, $slug));
            if (($found['state'] ?? '') !== $state) {
                throw $e;
            }
        }
        $this->getLog()->info('Racksail: ' . $change['action'] . ' ' . $slug . '.');

        return true;
    }

    /**
     * Sends a request to the panel and answers with its JSON. A request
     * the panel is still busy with, or that came too fast, is sent again
     * a few times; an error becomes a Server_Exception with the panel's
     * own words.
     *
     * @param array<string, mixed>|null $body
     * @param array<string, string>     $headers
     *
     * @return array<string, mixed>
     */
    private function call(string $method, string $path, ?array $body = null, array $headers = []): array
    {
        $verify = self::truthy($this->_config['config']['tls_verify'] ?? true);
        $options = [
            'headers' => array_merge([
                'Authorization' => 'Bearer ' . trim((string) $this->_config['accesshash']),
                'Accept' => 'application/json',
                'User-Agent' => 'FOSSBilling-Racksail/1.0',
            ], $headers),
            'timeout' => self::TIMEOUT,
            'verify_peer' => $verify,
            'verify_host' => $verify,
        ];
        if ($body !== null) {
            $options['json'] = $body;
        }
        $url = $this->baseUrl() . $path;
        $this->lastCode = '';
        for ($attempt = 1; ; ++$attempt) {
            try {
                $response = $this->getHttpClient()->request($method, $url, $options);
                $status = $response->getStatusCode();
                $content = $response->getContent(false);
                $retryAfter = $response->getHeaders(false)['retry-after'][0] ?? null;
            } catch (Server_Exception $e) {
                throw $e;
            } catch (Throwable $e) {
                throw new Server_Exception('Racksail at :url can\'t be reached: :error', [':url' => $this->baseUrl(), ':error' => $e->getMessage()]);
            }
            $data = $content === '' ? [] : json_decode($content, true);
            if (!is_array($data)) {
                $data = [];
            }
            if ($status < 400) {
                return $data;
            }
            $code = is_string($data['code'] ?? null) ? $data['code'] : '';
            $busy = $status === 429 || ($status === 409 && $code === 'changeset.duplicate_request');
            if ($busy && $attempt < self::RETRIES) {
                $this->pause(is_numeric($retryAfter) ? min(30, max(1, (int) $retryAfter)) : 2);

                continue;
            }
            $this->lastCode = $code;

            throw self::failure($status, $data);
        }
    }

    /** Waits before a request is sent again. */
    protected function pause(int $seconds): void
    {
        sleep($seconds);
    }

    /**
     * An error the panel answered with, in its own words and those of each
     * field it names.
     *
     * @param array<string, mixed> $problem
     */
    private static function failure(int $status, array $problem): Server_Exception
    {
        $detail = $problem['detail'] ?? $problem['title'] ?? ('the answer was HTTP ' . $status);
        $fields = [];
        foreach (is_array($problem['errors'] ?? null) ? $problem['errors'] : [] as $error) {
            if (is_array($error) && isset($error['message'])) {
                $fields[] = (isset($error['location']) ? $error['location'] . ': ' : '') . $error['message'];
            }
        }
        $message = 'Racksail: ' . $detail . ($fields === [] ? '' : ' (' . implode('; ', $fields) . ')');

        return new Server_Exception(':message', [':message' => $message], $status);
    }

    /** The panel's address: its hostname, or its IP address, and port. */
    private function baseUrl(): string
    {
        $host = $this->host();
        if (str_contains($host, ':') && !str_starts_with($host, '[')) {
            $host = '[' . $host . ']';
        }
        $port = (int) ($this->_config['port'] ?? 0);
        if ($port <= 0 || $port > 65535) {
            $port = self::DEFAULT_PORT;
        }
        $scheme = ($this->_config['config']['scheme'] ?? 'https') === 'http' ? 'http' : 'https';
        $default = $scheme === 'https' ? 443 : 80;

        return $scheme . '://' . $host . ($port === $default ? '' : ':' . $port);
    }

    private function host(): string
    {
        $host = trim((string) ($this->_config['host'] ?? ''));

        return $host !== '' ? $host : trim((string) ($this->_config['ip'] ?? ''));
    }

    /** A path of the API with its parameter filled in. */
    private function path(string $template, string $value): string
    {
        return (string) preg_replace('/\{[a-z]+\}/', rawurlencode($value), $template, 1);
    }

    /**
     * The values of an object that say something, leaving out empty ones.
     *
     * @param array<string, ?string> $values
     *
     * @return array<string, string>
     */
    private static function present(array $values): array
    {
        return array_filter($values, static fn ($v) => $v !== null && $v !== '');
    }

    private static function truthy(mixed $value): bool
    {
        return filter_var($value, FILTER_VALIDATE_BOOLEAN, FILTER_NULL_ON_FAILURE) ?? (bool) $value;
    }
}
