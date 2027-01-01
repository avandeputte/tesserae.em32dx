# Notices

- The power and wake handling in `app/js/platform/tizen.js` follows behaviour
  documented by **artRybka/Frame** (https://github.com/artRybka/Frame, MIT,
  Copyright (c) 2026 artRybka), docs/WAKE.md and docs/EXPERIMENTS.md. No code
  was copied; the findings are credited inline.
- The Tesserae REST client and wake cycle follow the structure of this
  author's tesserae.remarkable and tesserae.inkplate clients.
- The setup program (`setup/`) calls Samsung's certificate service as
  described in **gifflet/tizen-cert-cli**
  (https://github.com/gifflet/tizen-cert-cli, MIT, Copyright (c) 2026 gifflet),
  docs/SAMSUNG-CERT-API-SPEC.md. No code was copied. The two certificates in
  `setup/internal/samsung/ca/` are Samsung's public CA certificates, as shipped
  in Samsung's Certificate Extension 2.0.75.
- The layout of the package signatures was compared with a package signed by
  Tizen Studio, and cross-checked against **reisxd/tizen.js**
  (https://github.com/reisxd/tizen.js, GPL-3.0). No code was copied.
- Samsung, Tizen and E-Paper are trademarks of their owners.
