# Engineering Change Order System

Controls changes to drawings, parts and parts lists from the first request to the last exchanged print. A change is reviewed by each department, released for a day, and only then visible to the shop as the valid revision.

**Status:** compiled with Go 1.27.5 and checked on Windows on 22 December 2026 by an automated run
through its pages, forms and API with test data, plus unit tests for revision letters, parts list checks,
the day of effect, rejection and payback. It has not been used in production: try it with your own
drawings and parts lists first.

## Features

- **Change orders** with reason, affected items, new drawings, parts list edits, old stock, cost and saving.
- **Requests** from the shop floor, which are accepted into a change order or declined with a reason.
- **Review by department**: some review every change, others when asked. One rejection sends the change back with the reason.
- **Nobody approves their own work.** Whoever wrote, changed or submitted a change cannot decide it.
- **Checks before submission and again before release**: missing drawings, parts that are not released, obsolete parts still in a parts list, loops, two changes of one item.
- **Day of effect.** Old revision and old parts list stay valid until that day. Each parts list can be shown for any day.
- **Where-used** through all levels, shown for each affected item.
- **Interchangeability rule**: a part that does not fit in place of the old one needs a new number.
- **Tasks after release** for scrap, rework, returns and every controlled print, with late tasks on the overview.
- **Cost and payback**, reports on lead time, first-round approvals and reasons, CSV exports.
- **API** for ERP, MES or a scanner at the machine: is this print still valid?

## Set up

1. An administrator adds users, then the departments with the people who decide for them. Without a department no change can be approved.
2. Add the parts and drawings, one by one or by import (number, title, kind, revision, unit, cost per unit).
3. Enter today's parts list on the page of each assembly. This is possible until its first change order. After that, only change orders change it.
4. Add the places of the printed drawings, so that a release can ask for their exchange.

## How a change runs

| State | Meaning | Next |
|---|---|---|
| Draft | content can be changed | submit, cancel |
| In review | content is frozen, departments decide | approved, or back to draft |
| Approved | every department said yes | release, back to draft, cancel |
| Released | valid from the chosen day, tasks are running | close |
| Closed | valid, and all tasks are done | – |
| Cancelled | never became valid | – |

A released change cannot be undone. Correct it with another change order.

## Rules

- An item can be in one open change order only.
- The next revision is proposed: numbers count up and keep leading zeros. Letters skip I, O, Q, S, X and Z, as in ASME Y14.35, and Y is followed by AA. Another free revision can be entered. A used revision can never be used again.
- An item becomes obsolete only if no living assembly needs it after the change.
- New parts in a parts list must be released before or in the same change.
- A change cannot take effect in the past, or before an earlier released change of the same item.
- Cost = one-off cost + scrap (pieces × cost per unit) + rework (pieces × rework cost). It is fixed at release. Used up and returned pieces count as zero.
- Saving per year = saving per piece × pieces per year. Paid back after = cost ÷ (saving per year ÷ 12) months.
- A review is late after the number of days under Change rules, counted as calendar days.
- One person may decide for two departments if an administrator made that person a member of both.
- The rules for new numbers and drawing files can be switched off under Change rules.

<!-- included -->
## Included in the application

- Setup page that creates the first administrator with a one-time code from the console
- Users with four roles, password change and an administrator page to manage them
- API tokens with their own role, which can be revoked at any time
- Audit trail of changes, with who, when and what
- Download of a backup of all records from the browser
- Pages that adapt to phones, tablets and wide screens, and a print layout
- One program file with all pages inside: no database server, no Node.js, no Docker, no third-party packages
<!-- /included -->

## Run

Needs Go 1.24 or later and nothing else.

    go run .

Open http://127.0.0.1:8015 and enter the setup code printed in the terminal.

| Variable | Default | Meaning |
|---|---|---|
| `ADDR` | `127.0.0.1:8015` | listen address |
| `DATA_DIR` | `data` | data folder; one running copy per folder |
| `TLS_CERT`, `TLS_KEY` | – | serve HTTPS |
| `COOKIE_SECURE` | – | set to `true` behind an HTTPS proxy |

Run the unit tests with `go test ./...`

<!-- pages -->
## Pages

| Page | Address | Lowest role |
|---|---|---|
| Overview | `/dashboard` | Viewer |
| Change orders | `/changes` | Viewer |
| Requests | `/requests` | Viewer |
| Parts and drawings | `/items` | Viewer |
| Tasks | `/tasks` | Viewer |
| Reports | `/reports` | Viewer |
| Departments | `/departments` | Administrator |
| Change rules | `/settings` | Administrator |
| Users | `/admin/users` | Administrator |
| API tokens | `/admin/tokens` | Administrator |
| Audit trail | `/admin/audit` | Administrator |
| Download backup | `/admin/backup` | Administrator |
| Public start page | `/` | none |
| Health check | `/healthz` | none |
<!-- /pages -->

## Roles

| Role | Can do |
|---|---|
| Viewer | see items, valid drawings, change orders, tasks and reports |
| Reviewer | also send requests, decide for their departments, finish tasks, keep the list of prints, open drawings that are not released |
| Change engineer | also items, change orders, answers to requests, release, close |
| Administrator | also departments, change rules, users, API tokens, audit trail, backup |

## API

Create a token under API tokens. A viewer token can read. A reviewer token can also send requests.

    TOKEN=...
    BASE=http://127.0.0.1:8015/api/v1

    # may this print be used today?
    curl "$BASE/items/HSG-10/check?rev=04" -H "Authorization: Bearer $TOKEN"
    {"number":"HSG-10","revision":"04","ok":true,"reason":"","current":{"revision":"04",...},"next":{"revision":"05","valid_from":"2027-01-05",...}}

    # valid revision, next revision and parts list
    curl $BASE/items/PMP-100 -H "Authorization: Bearer $TOKEN"

    # the valid drawing
    curl -OJ $BASE/items/PMP-100/file -H "Authorization: Bearer $TOKEN"

    # released changes for the ERP, since a day or a time
    curl "$BASE/changes?since=2026-12-01" -H "Authorization: Bearer $TOKEN"

    # send a request
    curl -X POST $BASE/requests -H "Authorization: Bearer $TOKEN" \
      -d '{"item":"PMP-100","problem":"Thread M8 is too short","proposal":"M8x20"}'

<!-- endpoints -->
### All API endpoints

| Method | Address | Lowest role |
|---|---|---|
| GET | `/api/v1/items/{number}` | Viewer |
| GET | `/api/v1/items/{number}/check` | Viewer |
| GET | `/api/v1/items/{number}/file` | Viewer |
| GET | `/api/v1/changes` | Viewer |
| POST | `/api/v1/requests` | Reviewer |
<!-- /endpoints -->

## Limits

- Drawings are stored as files of any type and always downloaded. They are not displayed, compared or stamped. A drawing that is not valid is marked in its file name only.
- No CAD, PDM or ERP connection is included. The API gives the data. Nothing is sent to other systems.
- No e-mail. Each person sees open decisions on the overview.
- The serial number or lot of a change is information. The app decides by the day only.
- Alternative parts, variants and reference designators are not managed. A part appears once in a parts list.
- An approval is a signed-in click with name and time. It was not assessed against rules for electronic signatures, for example 21 CFR Part 11.
- Files up to 10 MB. All data, including the drawings, is held in memory, so use links to a PDM system for very large collections and switch the file rule off.

<!-- zenvosoft -->
## Data and security

- Data is stored in the data folder. Every change is written to disk before it is confirmed, and replayed after a crash.
- Passwords are stored as salted PBKDF2-SHA256 hashes with 600,000 rounds. API tokens are stored as hashes only.
- Sign-in is blocked for a few minutes after repeated wrong passwords, and sessions end after 12 hours.
- Forms are protected against cross-site requests, and pages are sent with a content security policy.
- The server listens on this computer only until you change `ADDR`. Turn on HTTPS before you use it over a network.
- To restore the records, save the backup as `snapshot.json` in an empty data folder and start the application. Files that the application keeps outside its records, where it has any, must be copied separately.

## Project layout

    main.go                 settings and start
    internal/domain/        records, business rules and calculations
    internal/handlers/      pages, forms, CSV exports and JSON API
    internal/platform/      storage, sign-in, audit trail and web server
    ui/templates/           HTML pages
    ui/static/              styles

Build one program file with `go build -trimpath -o bin/ .`

## About Zenvosoft

[Zenvosoft](https://www.zenvosoft.com) provides engineering and technology services for small and medium
businesses, with 20+ years of experience in software, automation and IT projects. We start with the work
your team does today, agree on a measurable result, and hand over code and documentation your team can maintain.

**What we do**

- [AI engineering](https://www.zenvosoft.com/services/ai-solutions)
- [Factory automation](https://www.zenvosoft.com/services/factory-automation)
- [Custom software](https://www.zenvosoft.com/services/custom-software-development)
- [Business automation](https://www.zenvosoft.com/services/business-process-automation)
- [Cloud and DevOps](https://www.zenvosoft.com/services/cloud-devops)
- [Data and analytics](https://www.zenvosoft.com/services/data-engineering-analytics)
- [Managed IT and security](https://www.zenvosoft.com/services/managed-it-cybersecurity)
- [Digital platforms](https://www.zenvosoft.com/services/commerce-digital-platforms)
- [SEO, technical SEO and AEO](https://www.zenvosoft.com/services/seo-technical-seo-aeo)

## Contact

Do you want this application adapted to your site, connected to your machines or ERP, or installed for you?

- Contact page: https://www.zenvosoft.com/contact
- Email: [hello@zenvosoft.com](mailto:hello@zenvosoft.com)
- Website: https://www.zenvosoft.com

## Contributors

Designed, written and maintained by **Zenvosoft**.

Copyright 2026 Zenvosoft.
<!-- /zenvosoft -->
