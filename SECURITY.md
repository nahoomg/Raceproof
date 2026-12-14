# Security policy

## Reporting a vulnerability in raceproof

Please report vulnerabilities through GitHub's private vulnerability reporting: open the repository's **Security** tab and choose **Report a vulnerability**. Don't open a public issue.

You'll get an answer within 7 days. Fixes ship in a patch release, and the advisory credits you unless you ask otherwise.

## Races you find in other projects

raceproof often finds races that are security bugs, such as redeeming one gift card twice. If you find one in someone else's app, report it to that project privately, through its own security policy, and give its maintainers time to fix it before you mention it in public.

## Scope

raceproof truncates and restores tables in the database it's pointed at. That's by design, and it refuses non-local databases unless you pass `--allow-remote-db`. Pointing it at a database you care about isn't a vulnerability in raceproof.
