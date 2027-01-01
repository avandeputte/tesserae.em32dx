# The setup page

`em32dx-setup` is one small program that opens a page in your browser. The page
asks for your panel's ID and your Tesserae address, gets the certificates from
Samsung with your own Samsung account, builds and signs the app, and serves it
to the panel. It replaces Tizen Studio, Certificate Manager and
`tools/package.sh` for people who only want the app on their panel.

> **Status (1 January 2027): new, and not yet proven on a panel.** The
> certificate step was tested against Samsung's service with an ordinary
> account (it issued a Partner certificate). The signing is checked three ways:
> `xmlsec1` (the library the panel uses) verifies the signatures, the fixed
> part of each signature has the same digest as in packages signed by Tizen
> Studio, and the layout matches such a package line for line. A package made
> by this program has not been installed on a panel yet. The route through
> Tizen Studio in the main README is the proven one.

## Run it

You need [Go](https://go.dev/dl/) 1.22 or newer and a checkout of this repository:

```sh
go run ./setup
```

The page opens at `http://127.0.0.1:8791/`. Leave the terminal window open while
you use it.

| Flag | Default | |
|---|---|---|
| `-data <folder>` | your user config folder, `tesserae-em32dx-setup` | where keys, certificates and the built app are kept |
| `-port <n>` | 8791 | the page's port on this computer |
| `-no-browser` | | only print the page's address |
| `-version` | | print the version and stop |

## What you do

1. **Panel ID.** Type your panel's DUID. With Samsung's `sdb` tool on the
   computer the page can read it from the panel (Developer Mode on, panel
   awake). See README step 4.
2. **Tesserae address**, as the panel reaches it. You can leave it empty and
   enter it on the panel's settings screen.
3. **Sign in with Samsung.** A tab opens on Samsung's own site. Samsung sends the
   result to this computer (`localhost:4794`), the program asks for the
   certificates, builds the app and signs it.
4. **Install address.** The page shows `http://<this computer>:8790/install`. Enter
   it as the panel's Custom app URL (README step 9), or download the two files
   and host them on a machine that is always on (README step 8). The page lists
   what the panel fetches.

Run it again for a new app version (no sign-in needed while the certificate is
good), for another panel (add its ID, sign in again), or once a year when the
certificate for your panel runs out.

## What it keeps, and where

Everything is in the data folder, readable by you only:

| File | |
|---|---|
| `author.key`, `author.crt` | **Your author certificate. Back these up.** An update installs over the app only if it carries the same author certificate, and Samsung does not issue the same one twice. The program never replaces it |
| `distributor.key`, `distributor.crt` | The Partner certificate that names your panels. Valid one year; replaced when you ask for a new one |
| `settings.json` | Your panel IDs and Tesserae address |
| `package/` | The signed `TessEM32dx.wgt`, `sssp_config.xml` and a record of the build |

The Samsung sign-in is kept in memory only and is gone when the program ends.
Your Samsung password never reaches the program: you type it on Samsung's site.

## What it talks to

- **Samsung:** `account.samsung.com` (the sign-in, in your browser) and
  `svdca.samsungqbe.com` (two certificate requests). Nothing else leaves your
  computer, and nothing goes to this project.
- **Your network:** the install address on port 8790 serves exactly two files,
  `sssp_config.xml` and `TessEM32dx.wgt`, to anything that can reach the
  computer. Both are meant for the panel; the package holds your Tesserae
  address and certificates that name your panel's ID, no keys.
- **The page itself** listens on `127.0.0.1` only, refuses requests that come
  under another host name, and needs a token that only the page it served
  carries.

## Limits worth knowing

- **Samsung does not document this service.** The program calls it the way
  Samsung's own Certificate Manager (extension 2.0.75) does; the details come
  from [gifflet/tizen-cert-cli](https://github.com/gifflet/tizen-cert-cli)'s
  description of that tool. Samsung can change or close it at any time, and its
  terms say nothing that clearly allows other clients. If it stops working, the
  Tizen Studio route still does.
- **One certificate, up to 50 panels**, all under your own Samsung account. This
  is not a way to sign for the public: each person runs the program with their
  own account.
- **Certificates made in Tizen Studio cannot be imported yet.** If your panel
  already runs the app signed with a Tizen Studio profile, a package from this
  program carries another author certificate and will not install over it.
  Keep using `tools/package.sh` for that panel, or reinstall (which loses the
  pairing).
- **EM32DX only.** Other Samsung e-paper sizes are untested.

## Working on it

```sh
go test ./setup/...                   # xmlsec1 is used when it is installed
go run ./setup/internal/devserver     # the page against a stand-in for Samsung
```

| Folder | |
|---|---|
| `setup/main.go` | Flags, the listener, opening the browser |
| `setup/internal/samsung` | The sign-in listener and the certificate requests |
| `setup/internal/pki` | Keys and certificate requests (the panel IDs go in as URIs) |
| `setup/internal/wgt` | Building the `.wgt` and its two XML signatures |
| `setup/internal/engine` | The steps and the files they keep; the install address |
| `setup/internal/panel` | Reading the DUID through `sdb` |
| `setup/internal/web` | The page and its API |
| `setup/internal/fake` | A stand-in for Samsung, for tests and the dev server |
| `appfiles.go`, `go.mod` (repository root) | Embed `app/` into the program |
