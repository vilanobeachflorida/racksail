<?php

declare(strict_types=1);

/*
 * Runs the Racksail server manager against a fake panel: php tests/run.php
 * from integrations/fossbilling. It needs PHP 8.1 or later and nothing else.
 *
 * Copyright (C) the Racksail contributors
 * SPDX-License-Identifier: AGPL-3.0-or-later
 */

require __DIR__ . '/fossbilling.php';
require __DIR__ . '/../Racksail.php';

/** The manager with the fake panel, and no waiting between retries. */
class Test_Manager extends Server_Manager_Racksail
{
    public array $pauses = [];

    protected function pause(int $seconds): void
    {
        $this->pauses[] = $seconds;
    }
}

$failures = 0;
$tests = 0;

function check(bool $ok, string $what): void
{
    global $failures;
    if (!$ok) {
        ++$failures;
        fwrite(STDERR, "  FAIL: {$what}\n");
    }
}

function same(mixed $want, mixed $got, string $what): void
{
    check($want === $got, $what . ': want ' . var_export($want, true) . ', got ' . var_export($got, true));
}

function test(string $name, callable $body): void
{
    global $tests, $failures;
    ++$tests;
    $before = $failures;
    try {
        $body();
    } catch (Throwable $e) {
        ++$failures;
        fwrite(STDERR, "  FAIL: threw " . get_class($e) . ': ' . $e->getMessage() . "\n");
    }
    echo ($failures === $before ? 'ok   ' : 'FAIL ') . $name . "\n";
}

function json(int $status, array $body, array $headers = []): Test_Response
{
    return new Test_Response($status, json_encode($body), $headers);
}

function manager(array $routes = [], array $options = []): Test_Manager
{
    $m = new Test_Manager($options + ['host' => 'panel.racksail.com', 'accesshash' => 'rs_token', 'port' => '']);
    $m->http = new Test_Http($routes);

    return $m;
}

function account(string $username = 'acme1', string $plan = 'Business Pro'): Server_Account
{
    $client = (new Server_Client())->setId(42)->setEmail('jo@racksail.com')->setFullName('Jo Doe')->setCompany('Acme');

    return (new Server_Account())
        ->setUsername($username)
        ->setPassword('a long enough password')
        ->setDomain('acme.racksail.com')
        ->setClient($client)
        ->setPackage((new Server_Package())->setName($plan));
}

/** The JSON body of a recorded request. */
function body(array $request): array
{
    return $request['options']['json'] ?? [];
}

$provisioned = static fn (): Test_Response => json(202, [
    'changeSet' => ['id' => 'chg_1', 'state' => 'applying'],
    'account' => 'acct_1',
    'customer' => 'cust_1',
    'owner' => 'user_1',
]);

test('opens the account on its plan, with its owner and their password', function () use ($provisioned) {
    $m = manager([
        'POST /api/v1/hosting/provisioning/accounts' => $provisioned,
        'PUT /api/v1/core/users/user_1/password' => static fn () => new Test_Response(204, ''),
    ]);
    same(true, $m->createAccount(account()), 'created');
    [$open, $password] = $m->http->requests;
    same('https://panel.racksail.com:8443/api/v1/hosting/provisioning/accounts', $open['url'], 'url');
    same('Bearer rs_token', $open['options']['headers']['Authorization'], 'token');
    check(str_starts_with($open['options']['headers']['Idempotency-Key'] ?? '', 'fossbilling-'), 'an idempotency key');
    $input = body($open);
    same('acme1', $input['slug'], 'slug');
    same('Acme', $input['name'], 'name');
    same('business-pro', $input['plan'], 'plan');
    same(['system' => 'fossbilling', 'service' => 'acme1', 'customer' => '42'], $input['billing'], 'billing');
    same(['username' => 'acme1', 'name' => 'Jo Doe', 'email' => 'jo@racksail.com'], $input['owner'], 'owner');
    same(['email' => 'jo@racksail.com', 'name' => 'Jo Doe'], $input['contact'], 'contact');
    same(true, $input['noWelcome'], 'FOSSBilling sends the welcome');
    same('Ordered in FOSSBilling for acme.racksail.com.', $input['note'], 'note');
    same('PUT', $password['method'], 'password method');
    same(['password' => 'a long enough password'], body($password), 'password');
});

test('opens the same account again when an order is retried', function () use ($provisioned) {
    $m = manager([
        'POST /api/v1/hosting/provisioning/accounts' => $provisioned,
        'PUT /api/v1/core/users/user_1/password' => static fn () => new Test_Response(204, ''),
    ]);
    $m->createAccount(account());
    $m->createAccount(account()->setPassword('another password altogether'));
    $key = $m->http->requests[0]['options']['headers']['Idempotency-Key'];
    same($key, $m->http->requests[2]['options']['headers']['Idempotency-Key'], 'the same key');
    same(
        'fossbilling-' . substr(hash('sha256', "fossbilling\0" . "42\0acme1\0business-pro"), 0, 40),
        $key,
        'a key made of the order alone',
    );
    check(
        !str_contains($key, substr(hash('sha256', "acme1\0a long enough password"), 0, 40)),
        'no trace of the password',
    );
});

test('takes the plan a hosting plan names', function () use ($provisioned) {
    $m = manager(['POST /api/v1/hosting/provisioning/accounts' => $provisioned, 'PUT /api/v1/core/users/user_1/password' => static fn () => new Test_Response(204, '')]);
    $a = account();
    $a->getPackage()->setCustomValue('racksail_plan', 'plan_01j9');
    $m->createAccount($a);
    same('plan_01j9', body($m->http->requests[0])['plan'], 'plan');
});

test('leaves reseller hosting to the panel', function () {
    $m = manager();
    $a = account()->setReseller(true);
    try {
        $m->createAccount($a);
        check(false, 'refused');
    } catch (Server_Exception $e) {
        check(str_contains($e->getMessage(), 'reseller'), 'says why');
    }
    same([], $m->http->requests, 'asked nothing');
});

test('says what the panel found wrong', function () {
    $m = manager(['POST /api/v1/hosting/provisioning/accounts' => static fn () => json(422, [
        'status' => 422,
        'code' => 'core.invalid',
        'detail' => 'Some values aren\'t valid.',
        'errors' => [['location' => 'body.plan', 'code' => 'hosting.no_such_plan', 'message' => 'There is no plan business-pro for this account.']],
    ])]);
    try {
        $m->createAccount(account());
        check(false, 'failed');
    } catch (Server_Exception $e) {
        same('Racksail: Some values aren\'t valid. (body.plan: There is no plan business-pro for this account.)', $e->getMessage(), 'message');
        same(422, $e->getCode(), 'code');
    }
});

test('suspends, unsuspends and terminates by the account\'s short name', function () {
    $ok = static fn () => json(202, ['id' => 'chg_2', 'state' => 'applying']);
    $m = manager(['POST /api/v1/hosting/provisioning/accounts/acme1' => $ok], ['config' => ['retention_days' => '14']]);
    $m->suspendAccount(account());
    $m->unsuspendAccount(account());
    $m->cancelAccount(account());
    same(
        [['action' => 'suspend', 'reason' => 'billing'], ['action' => 'unsuspend'], ['action' => 'terminate', 'retentionDays' => 14]],
        array_map('body', $m->http->requests),
        'changes',
    );
});

test('takes an account already in the state asked for as done', function () {
    $m = manager([
        'POST /api/v1/hosting/provisioning/accounts/acme1' => static fn () => json(422, ['status' => 422, 'code' => 'hosting.wrong_state', 'detail' => 'The account is suspended, so it can\'t be suspended.']),
        'GET /api/v1/hosting/provisioning/accounts/acme1' => static fn () => json(200, ['state' => 'suspended']),
    ]);
    same(true, $m->suspendAccount(account()), 'suspended already');
    try {
        $m->unsuspendAccount(account());
        check(false, 'an account still suspended fails to unsuspend');
    } catch (Server_Exception $e) {
        check(str_contains($e->getMessage(), 'suspended'), 'says why');
    }
});

test('takes an account removed for good as terminated', function () {
    $m = manager();
    same(true, $m->cancelAccount(account()), 'cancelled');
    try {
        $m->suspendAccount(account());
        check(false, 'a missing account fails to suspend');
    } catch (Server_Exception $e) {
        check(str_contains($e->getMessage(), "doesn't exist"), 'says why');
    }
});

test('moves an account to the plan of its new hosting plan', function () {
    $m = manager(['POST /api/v1/hosting/provisioning/accounts/acme1' => static fn () => json(202, ['id' => 'chg_3'])]);
    $m->changeAccountPackage(account(), (new Server_Package())->setName('Starter'));
    same(['action' => 'change_plan', 'plan' => 'starter'], body($m->http->requests[0]), 'change');
});

test('changes the password of the account\'s own owner', function () {
    $m = manager([
        'GET /api/v1/hosting/provisioning/accounts/acme1' => static fn () => json(200, ['owners' => [
            ['id' => 'user_9', 'username' => 'helper'],
            ['id' => 'user_1', 'username' => 'acme1'],
        ]]),
        'PUT /api/v1/core/users/user_1/password' => static fn () => new Test_Response(204, ''),
    ]);
    same(true, $m->changeAccountPassword(account(), 'another long password'), 'changed');
    same(['password' => 'another long password'], body($m->http->requests[1]), 'password');
});

test('reads whether an account is suspended', function () {
    $m = manager(['GET /api/v1/hosting/provisioning/accounts/acme1' => [json(200, ['state' => 'suspended']), json(200, ['state' => 'active'])]]);
    same(true, $m->synchronizeAccount(account())->getSuspended(), 'suspended');
    same(false, $m->synchronizeAccount(account()->setSuspended(true))->getSuspended(), 'active');
});

test('signs people in where the account\'s panel is', function () {
    $m = manager(['GET /api/v1/hosting/provisioning/accounts/acme1' => [json(200, ['panelUrl' => 'https://panel.brightweb.racksail.com/']), json(500, ['detail' => 'down'])]]);
    same('https://panel.brightweb.racksail.com/', $m->getLoginUrl(account()), 'the reseller\'s panel');
    same('https://panel.racksail.com:8443/', $m->getLoginUrl(account()), 'the server\'s, when the panel fails');
    same('https://panel.racksail.com:8443/', $m->getLoginUrl(), 'without an account');
});

test('sends a request again while the panel is busy with it', function () {
    $m = manager(['GET /api/v1/hosting/overview' => [
        json(429, ['code' => 'core.rate_limited', 'detail' => 'Too many requests.'], ['retry-after' => ['3']]),
        json(409, ['code' => 'changeset.duplicate_request', 'detail' => 'Busy.']),
        json(200, ['accounts' => 0]),
    ]]);
    same(true, $m->testConnection(), 'connected');
    same([3, 2], $m->pauses, 'waited');
});

test('says when the panel can\'t be reached', function () {
    $m = manager(['GET /api/v1/hosting/overview' => 'unreachable']);
    try {
        $m->testConnection();
        check(false, 'failed');
    } catch (Server_Exception $e) {
        check(str_contains($e->getMessage(), "can't be reached: Connection refused"), $e->getMessage());
    }
});

test('reaches the panel at its address and port', function () {
    $ok = ['GET /api/v1/hosting/overview' => static fn () => json(200, [])];
    foreach ([
        [['host' => 'panel.racksail.com', 'port' => '443'], 'https://panel.racksail.com/'],
        [['host' => '', 'ip' => '2001:db8::1', 'port' => 8443], 'https://[2001:db8::1]:8443/'],
        [['host' => 'localhost', 'port' => '7307', 'config' => ['scheme' => 'http']], 'http://localhost:7307/'],
    ] as [$options, $want]) {
        $m = manager($ok, $options);
        $m->testConnection();
        same($want . 'api/v1/hosting/overview', $m->http->requests[0]['url'], 'url');
    }
});

test('needs a hostname and a token', function () {
    foreach ([['host' => '', 'ip' => ''], ['accesshash' => '']] as $options) {
        try {
            new Test_Manager($options + ['host' => 'panel.racksail.com', 'accesshash' => 'rs_token']);
            check(false, 'refused ' . json_encode($options));
        } catch (Server_Exception $e) {
            check($e->getMessage() !== '', 'says why');
        }
    }
});

test('makes short names Racksail takes', function () {
    same('acme1', Server_Manager_Racksail::slugOf('acme1'), 'kept');
    same('u42shop', Server_Manager_Racksail::slugOf('42-Shop'), 'starts with a letter');
    same('ab0', Server_Manager_Racksail::slugOf('Ab'), 'at least three characters');
    same(16, strlen(Server_Manager_Racksail::slugOf('averyveryverylongusername')), 'at most sixteen');
    $m = manager();
    for ($i = 0; $i < 20; ++$i) {
        check((bool) preg_match('/^[a-z][a-z0-9]{2,15}$/', $m->generateUsername('42-shop.racksail.com')), 'a valid generated name');
    }
    same(14, $m->getPasswordLength(), 'long passwords');
});

test('refuses what Racksail accounts keep', function () {
    $m = manager();
    foreach (['changeAccountUsername' => 'acme2', 'changeAccountIp' => '203.0.113.9'] as $method => $value) {
        try {
            $m->{$method}(account(), $value);
            check(false, $method . ' refused');
        } catch (Server_Exception) {
        }
    }
    same(true, $m->changeAccountDomain(account(), 'acme.example'), 'domains are the panel\'s');
});

echo "\n{$tests} tests, {$failures} failures\n";
exit($failures === 0 ? 0 : 1);
