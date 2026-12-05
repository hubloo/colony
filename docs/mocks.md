# Mocks

A service of `type: mock` fakes an outside API an environment calls (SMS, push, payments…): the
service of Colony answers it itself, from the routes its repository keeps, and keeps what it was
asked. No container runs. An official fake of a provider (stripe-mock) stays a container.

```yaml
# colony.yaml
services:
  sms: { type: mock, routes: mocks/sms }
env:
  SMS_API_URL: ${services.sms.url}
```

```yaml
# mocks/sms/messages.yaml
- name: a number that does not exist
  when: { method: POST, path: '/v1/accounts/{account}/messages', body: { To: '+15550000000' } }
  respond: { status: 400, json: { code: 21211 } }
- name: send an SMS
  when: { method: POST, path: '/v1/accounts/{account}/messages', body: { To: '*' } }
  respond: { status: 201, json: { sid: 'SM_{{body.To}}', account: '{{path.account}}' } }
```

## Routes

- `routes` is a folder of the repository; each of its `.yaml` (or `.yml`) files is a list of
  routes. The files are read in alphabetical order, at each request, from the worktree of the
  environment, and so is its `colony.yaml`: a branch changes its routes at once.
- The first route that matches answers. `when` matches the method, the path, and query
  parameters, headers and fields of the body; each given must match.
  - The path is matched segment by segment: `{name}` takes one segment, `**` at the end takes the
    rest (`{{path.rest}}`). A path holding `{` is quoted in YAML.
  - The fields of the body are those of a JSON object (`a.b` for a nested one, `tokens.0` for the
    first of a list) or of a form.
  - A value `'*'` asks only that the parameter, header or field be there; any other value is
    matched exactly.
- `respond` gives a status (200 by default), headers, and `json` or `body`, not both. Their strings
  may name what was asked: `{{path.<name>}}`, `{{query.<name>}}`, `{{body.<field>}}`.
- A request no route matches is answered 404, saying so, and kept too.
- `colony validate` reads the routes as the service will. A file that is a link, or a file with
  another name (a hard link), is refused: the routes are read inside the worktree alone. An error
  names a file and a line, never its text.

## The URL of a mock

`${services.<mock>.url}` is on the Mac alone: `http://127.0.0.1:19990/m/<key>/<mock>`. The service
answers the mocks of every environment on that address of the loopback, from its start to its
stop; `COLONY_MOCKS_ADDR` gives it another (an IP of the loopback and a port, `0` for any port
free: docs/conventions/config.md), and a URL always names the address it listens on. With port `0`
the port, and so the URLs of the mocks, change at each start of the service: a command is given
them anew at each run, but a process or an app that read them before the service started again
keeps URLs nothing answers any more. The key is
made of the name of the environment and of when it was made, with a secret of the root (an HMAC,
`colony/mocks.secret`, `0600`, made once and kept): another environment has its own, an
environment made again under the same name too, and a program that does not read the root, a page
of a browser among them, cannot guess it. `base/` reaches no mock: a variable of `env` naming one
is left out of its commands.

When the service cannot listen at the address (another program holds it, the service of another
root among them), it runs without its mocks and says so in its log, with the error it got: the
rest of it works, but the commands of an environment declaring a mock are refused before they
claim anything, and so are `colony mock calls` and `colony mock clear` (`MOCKS_NOT_SERVED`, exit
4), naming the address and the error, until the service starts again on an address free. A
command never calls whatever holds that address in the place of its mock.

## The calls

A mock keeps the last 1000 calls of each environment, in memory: the time, the method, the path and
query, the headers, the body (its first 256 KiB), the route that answered (`messages.yaml#2`, none
when no route matched) and the status. A call is kept before it is answered: whoever got the
answer finds it. The calls are forgotten when the service stops and when the environment goes
(`colony env rm`, or the cleanup of an environment whose worktree is gone); an environment made
again under the same name starts with none.

A header that carries a credential is kept by its name, its value `(hidden)`: a header whose name
holds `auth`, `cookie`, `token`, `secret`, `password`, `session`, `signature`, `credential`,
`api-key` or `apikey`, whatever its case, `_` read as `-` (`Authorization`, `Proxy-Authorization`,
`Cookie`, `X-Api-Key`…). So is a parameter of the query, and a field of a body of JSON, at any
depth, or of a form (`access_token`, `user.password`, `client_secret`), the rest as it came. A
route still matches its value.

- `colony mock calls [mock] [--json]` lists the calls of the mocks of the current environment, a
  mock or every one its `colony.yaml` declares, oldest first: a line per call, its time, its
  method, its path and query, its status and the route that answered. `--json` gives every field,
  the calls of every mock in one list, oldest first, each naming its mock. A mock its `colony.yaml`
  does not declare is refused (`UNKNOWN_MOCK`, exit 2), naming those it does.

```
$ colony mock calls
push: 0 call(s)
sms: 2 call(s)
  09:01:12  POST   /v1/accounts/AC1/messages  201  messages.yaml#2
  09:01:15  GET    /v1/status?id=4  404  no route matches
```

- `colony mock clear [mock]` forgets the calls of a mock, or of every one, and names them.
- For the tests: `GET` on `${services.<mock>.url}/_colony/calls` gives the calls of the mock as
  JSON, `DELETE` forgets them.
