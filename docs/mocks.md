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

`${services.<mock>.url}` is on the Mac alone: `http://127.0.0.1:19990/m/<key>/<mock>`. The key is
made of the name of the environment and of when it was made, with a secret of the root (an HMAC):
another environment has its own, an environment made again under the same name too, and a program
that does not read the root, a page of a browser among them, cannot guess it. `base/` reaches no
mock: a variable of `env` naming one is left out of its commands.

## The calls

A mock keeps the last 1000 calls of each environment, in memory: the time, the method, the path and
query, the headers, the body (its first 256 KiB), the route that answered (`messages.yaml#2`, none
when no route matched) and the status. They are forgotten when the service stops and when the
environment goes; an environment made again under the same name starts with none.

A header that carries a credential is kept by its name, its value `(hidden)`: a header whose name
holds `auth`, `cookie`, `token`, `secret`, `password`, `session`, `signature`, `credential`,
`api-key` or `apikey` (`Authorization`, `Proxy-Authorization`, `Cookie`, `X-Api-Key`…). A route
still matches its value.

- `colony mock calls [mock] [--json]` lists the calls of the mocks of the current environment,
  oldest first; `--json` gives every field. `colony mock clear [mock]` forgets them.
- For the tests: `GET` on `${services.<mock>.url}/_colony/calls` gives the calls of the mock as
  JSON, `DELETE` forgets them.
