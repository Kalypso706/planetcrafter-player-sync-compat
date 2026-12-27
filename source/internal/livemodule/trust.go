package livemodule

// Build-time trust pin in standard base64 PKIX DER. A build without an
// injected key rejects all live modules.
var publicKeyDER string
