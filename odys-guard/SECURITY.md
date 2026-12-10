# Security policy

## Reporting a vulnerability

Please report vulnerabilities in ODYS Guard privately, through GitHub's private vulnerability reporting:
on https://github.com/psekashyap/odys-guard, open the Security tab and choose "Report a vulnerability".
Do not post exploit details in a public issue.

Include the Guard version (`guard --version`), the Kubernetes version, the relevant part of the policy
and chart values, and the smallest sequence of requests that shows the problem. A red-team case
(`redteam/cases/`) is the most useful form.

## Supported versions

| version | supported |
|---|---|
| 0.1.x | yes |

## Scope

The threat model is [docs/SECURITY.md](docs/SECURITY.md); section 8 lists what Guard does not protect
against, and [docs/SECURITY-REVIEW.md](docs/SECURITY-REVIEW.md) lists the findings still open. A report
of something listed there as out of scope or open is still welcome if it shows a worse effect than the
document states.
