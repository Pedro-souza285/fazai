package browser

// HostName is the native messaging host name used by the extension and its manifests.
const HostName = "com.fazai.browser"

// ExtensionID is the deterministic Chromium extension ID derived from ManifestKey.
const ExtensionID = "ffjknmdagadmjdipnkiijkgplmoianch"

// ManifestKey is the public RSA SPKI key, base64-encoded as Chromium manifest keys are. The
// private key does not exist in fazai: Chromium uses the public key only to derive ExtensionID.
const ManifestKey = "MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEA28jfefvhy2rivLrYWxZ7a/2sNTcNg+cMHn6r7FbuItWdHgK0dvMWLz2C2pnSBsHKhCS7osZIwMPsTEVNJ+i3/qyewJa68JGJjC5TmHdMFCPy/h6KunDI54kBND6HeZa0yMrNHUkqL/Ulhv6rmdIzNImJTGkyV/TaLi0P+ARTEnmTrRoW9Dsh/DzrMOMLHTN2oNHr4LK86bbYl205lSxCTzyyBM2g7C9L0pYiLCs8PA2+Gi65fNGFsk28BjMolomGNYZs/Xe1u9fQr2HYVTxWDOOYIcGllGegl+wbRO+3+uM27k+YV99Ggl/aiPZ2VwMxSCEgOY/3qc5d5108a/9yMwIDAQAB"
