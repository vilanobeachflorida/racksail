<?php

declare(strict_types=1);

/*
 * Stand-ins for the FOSSBilling classes the server manager uses, with the
 * signatures FOSSBilling gives them, so the manager runs without a
 * FOSSBilling installation.
 *
 * Copyright (C) the Racksail contributors
 * SPDX-License-Identifier: AGPL-3.0-or-later
 */

class Server_Exception extends Exception
{
    public function __construct(string $message, ?array $variables = null, int $code = 0)
    {
        parent::__construct(is_array($variables) ? strtr($message, $variables) : $message, $code);
    }
}

class Server_Client
{
    private ?int $id = null;
    private ?string $email = null;
    private ?string $fullName = null;
    private ?string $company = null;

    public function getId(): ?int
    {
        return $this->id;
    }

    public function setId(int $id): static
    {
        $this->id = $id;

        return $this;
    }

    public function getEmail(): ?string
    {
        return $this->email;
    }

    public function setEmail(?string $email): static
    {
        $this->email = $email;

        return $this;
    }

    public function getFullName(): ?string
    {
        return $this->fullName;
    }

    public function setFullName(?string $fullName): static
    {
        $this->fullName = $fullName;

        return $this;
    }

    public function getCompany(): ?string
    {
        return $this->company;
    }

    public function setCompany(?string $company): static
    {
        $this->company = $company;

        return $this;
    }
}

class Server_Package
{
    private ?string $name = null;
    private array $custom = [];

    public function getName(): ?string
    {
        return $this->name;
    }

    public function setName(?string $name): static
    {
        $this->name = $name;

        return $this;
    }

    public function setCustomValue(string $param, ?string $value): static
    {
        $this->custom[$param] = $value;

        return $this;
    }

    public function getCustomValue(string $param): ?string
    {
        return $this->custom[$param] ?? null;
    }
}

class Server_Account
{
    private ?string $username = null;
    private ?string $password = null;
    private ?string $domain = null;
    private ?Server_Client $client = null;
    private ?Server_Package $package = null;
    private ?bool $reseller = false;
    private ?bool $suspended = false;

    public function getUsername(): ?string
    {
        return $this->username;
    }

    public function setUsername(?string $username): static
    {
        $this->username = $username;

        return $this;
    }

    public function getPassword(): ?string
    {
        return $this->password;
    }

    public function setPassword(?string $password): static
    {
        $this->password = $password;

        return $this;
    }

    public function getDomain(): ?string
    {
        return $this->domain;
    }

    public function setDomain(?string $domain): static
    {
        $this->domain = $domain;

        return $this;
    }

    public function getClient(): ?Server_Client
    {
        return $this->client;
    }

    public function setClient(?Server_Client $client): static
    {
        $this->client = $client;

        return $this;
    }

    public function getPackage(): Server_Package
    {
        return $this->package;
    }

    public function setPackage(?Server_Package $package): static
    {
        $this->package = $package;

        return $this;
    }

    public function getReseller(): ?bool
    {
        return $this->reseller;
    }

    public function setReseller(bool $reseller): static
    {
        $this->reseller = $reseller;

        return $this;
    }

    public function getSuspended(): ?bool
    {
        return $this->suspended;
    }

    public function setSuspended(bool $suspended): static
    {
        $this->suspended = $suspended;

        return $this;
    }
}

/** A logger that keeps what it is told. */
class Test_Log
{
    public array $lines = [];

    public function __call(string $level, array $args): void
    {
        $this->lines[] = $level . ': ' . ($args[0] ?? '');
    }
}

/** A response of the fake HTTP client, as Symfony's HttpClient answers. */
class Test_Response
{
    public function __construct(private int $status, private string $content, private array $headers = [])
    {
    }

    public function getStatusCode(): int
    {
        return $this->status;
    }

    public function getContent(bool $throw = true): string
    {
        return $this->content;
    }

    public function getHeaders(bool $throw = true): array
    {
        return $this->headers;
    }
}

/** An HTTP client that answers from a test's routes and keeps every request. */
class Test_Http
{
    /** @var list<array{method: string, url: string, options: array}> */
    public array $requests = [];

    /** @param array<string, callable|list<Test_Response>> $routes by "METHOD path" */
    public function __construct(public array $routes = [])
    {
    }

    public function request(string $method, string $url, array $options = []): Test_Response
    {
        $this->requests[] = ['method' => $method, 'url' => $url, 'options' => $options];
        $key = $method . ' ' . parse_url($url, PHP_URL_PATH);
        $route = $this->routes[$key] ?? null;
        if (is_callable($route)) {
            return $route($options);
        }
        if (is_array($route) && $route !== []) {
            return array_shift($this->routes[$key]);
        }
        if ($route === 'unreachable') {
            throw new RuntimeException('Connection refused');
        }

        return new Test_Response(404, json_encode(['status' => 404, 'code' => 'core.not_found', 'detail' => 'The account doesn\'t exist or was deleted.']));
    }
}

/** FOSSBilling's base class of server managers, as the manager extends it. */
abstract class Server_Manager
{
    protected array $_config = [
        'ip' => null,
        'host' => null,
        'secure' => false,
        'username' => null,
        'password' => null,
        'accesshash' => null,
        'config' => null,
        'port' => null,
        'passwordLength' => null,
    ];

    /** The HTTP client the manager sends its requests with. */
    public ?object $http = null;
    public Test_Log $log;

    public function __construct(array $options)
    {
        foreach (['ip', 'host', 'username', 'password', 'accesshash', 'passwordLength', 'config', 'port'] as $key) {
            if (isset($options[$key])) {
                $this->_config[$key] = $options[$key];
            }
        }
        if (isset($options['secure'])) {
            $this->_config['secure'] = (bool) $options['secure'];
        }
        $this->log = new Test_Log();
        $this->init();
    }

    protected function init()
    {
    }

    public static function getSecretFields(): array
    {
        return [];
    }

    public function generateUsername(string $domain)
    {
        return substr(preg_replace('/[^A-Za-z0-9]/', '', $domain), 0, 7) . random_int(0, 9);
    }

    public function getPasswordLength(): int
    {
        return (int) ($this->_config['passwordLength'] ?? 10);
    }

    public function getLog()
    {
        return $this->log;
    }

    public function getHttpClient()
    {
        return $this->http;
    }

    abstract public function getLoginUrl(?Server_Account $account);

    abstract public function getResellerLoginUrl(?Server_Account $account);

    abstract public function testConnection();

    abstract public function createAccount(Server_Account $account);

    abstract public function synchronizeAccount(Server_Account $account);

    abstract public function suspendAccount(Server_Account $account);

    abstract public function unsuspendAccount(Server_Account $account);

    abstract public function cancelAccount(Server_Account $account);

    abstract public function changeAccountPassword(Server_Account $account, string $newPassword);

    abstract public function changeAccountUsername(Server_Account $account, string $newUsername);

    abstract public function changeAccountDomain(Server_Account $account, string $newDomain);

    abstract public function changeAccountIp(Server_Account $account, string $newIp);

    abstract public function changeAccountPackage(Server_Account $account, Server_Package $package);
}
