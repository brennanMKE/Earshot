# Earshot website

The static site behind [earshot.sstools.co](https://earshot.sstools.co/).
Plain HTML and one hand-written stylesheet, with no build step and no
third-party scripts or fonts. The layout follows batty.sstools.co, and the
palette comes from the banner.

| File | Purpose |
| --- | --- |
| `index.html` | What Earshot is, the API at a glance, how to run it |
| `privacy.html` | What happens to audio; keep it true to the code |
| `llms.txt` | Plain index for agents; update when `CONTRACT.md` changes |
| `robots.txt` | Allows all |
| `assets/` | Banner (JPEG copy of `docs/images/earshot-banner.png`), favicon, touch icon |

Add `changelog.html` (one `<article id="vX-Y-Z">` per release) with the first
tagged release. Add a generator only for derived content, and give it a
`--check` mode that runs before deploy.

## Preview locally

```sh
batty server serve website --open
```

## Deploy

Served from `photon:/var/www/vhosts/earshot.sstools.co/` (set in
`scripts/website-target.sh`). Deploying is user-run, or done with the
user's go-ahead each time.

```sh
scripts/deploy-website.sh -n   # dry run: read the list
scripts/deploy-website.sh
```

The script never uses `--delete`. To remove a file from the site, remove it
from the server by hand.

Post-deploy checks, with `curl -sI`: `/`, `/privacy.html`, `/llms.txt`,
`/robots.txt` and `/assets/earshot-banner.jpg` return 200, and `llms.txt` is
`text/plain; charset=UTF-8`. A 403 means a file without world read.

The vhost, the `*.sstools.co` wildcard certificate and DNS belong to the AWS agent.
