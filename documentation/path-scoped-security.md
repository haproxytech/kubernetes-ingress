# Path-scoped security rules

Some annotations configure a security check that is decided by the path of the
request:

| Annotation | Effect |
|---|---|
| `auth-type`, `auth-secret`, `auth-realm` | HTTP authentication challenge |
| `allow-list` (and the deprecated `whitelist`) | source addresses allowed to reach the route |
| `deny-list` (and the deprecated `blacklist`) | source addresses refused on the route |

The controller turns each of them into a HAProxy rule whose condition compares
the request path with the path of the annotated route:

```haproxy
http-request auth realm "..." unless { http_auth_group(...) ... } if { var(txn.path_match) -m dom <rule-id> }
http-request deny if { var(txn.path_match) -m dom <rule-id> }
```

Such a rule **filters requests, it does not protect a resource**. This page
explains why, what the controller reports about it, and what to do instead.

## Why a path rule cannot protect a resource

A resource has many equivalent spellings, and each component in the chain decodes
a different subset of them. The HAProxy configuration manual lists them in
section *7.5. Secure filtering of HTTP requests*:

| Request path | Why it may reach the same resource |
|---|---|
| `/Admin` | case-insensitive file systems or applications |
| `/admin/` | trailing slash |
| `//admin` | repeated slashes are merged |
| `/./admin` | `.` segment is dropped |
| `/public/../admin` | `..` segment is resolved |
| `/%61dmin` | percent-encoded character, decoded by the server |
| `/%2e/admin` | percent-encoded dot segment, decoded then dropped |
| `/%u0061dmin` | non-standard `%u` encoding, supported by some servers |
| `/\admin`, `/%5Cadmin` | backslash used as a directory delimiter |
| `/;x=1/admin` | path parameters, dropped by some frameworks |
| `/admin%00.png` | truncation at an encoded NUL by some servers |
| `/admin%3ffoo` | `%3f` turned into `?` by some proxies |
| `/%2561dmin` | percent-encoded `%`, resolved by some proxies |

The same manual concludes that no rule can protect such a resource, that it
cannot be solved by rewriting the request either, and that *the only valid
normalization is the one done by the component which will interpret the request*.
This is why the controller does not normalize request paths: it cannot know how
the workload behind it will decode them, and a rewrite would either miss aliases
or break requests that legitimately rely on encoded delimiters.

Consequence: if the protected resource is also reachable through another route
that reaches the same workload - typically a `/` catchall pointing at the same
Service - then a request spelled through that other route is served by that
workload, and the security rule attached to the protected path is never
evaluated.

## What the controller reports

When an ingress carrying one of these annotations gets a route, the controller
logs a warning once per ingress and per set of annotations, for example:

```
WARNING  Ingress 'demo/admin': annotation(s) auth-type decide on the request path, and a path has
many equivalent spellings (...) that each backend decodes differently. This therefore filters
requests, it does not protect the resource: ...
```

The same warning is emitted for annotations set on the main ConfigMap, where the
scope is every route of every host.

The warning is informative: it is emitted at most once per ingress configuration,
never per request, and it does not change the generated configuration. Operators
who accept the configuration can ignore it; it disappears from the output when
the annotations are removed.

## What to do instead

1. **Serve the private content from a distinct workload.** A distinct Service is
   not enough when its selector points at the same pods: the process serving the
   public route must not be able to serve the private resource.
2. **Restrict it at the network level** with a `NetworkPolicy`, so the pod is not
   reachable even if routing is wrong.
3. **Enforce it in the application**, on the resource identity rather than on the
   path prefix.
4. If a filter is still wanted at the edge, use it as a cheap additional layer,
   never as the only protection. Well suited: blocking known scanners and
   well-known patterns before they reach the workloads.

A genuine access control at the edge has to be an allow-list with a default deny:
whatever an unexpected request looks like, it is not on the list and is rejected.
That is not something the annotations above can express - they name what must be
protected, which is exactly the pattern the HAProxy manual describes as
unreliable.

## Reference

- HAProxy configuration manual, section *7.5. Secure filtering of HTTP requests*,
  and its *10.4. Path handling and security considerations* for FastCGI.
- The controller's own reproduction of the issue, with and without a shared
  backend, is covered by the integration tests of the path routing maps.
