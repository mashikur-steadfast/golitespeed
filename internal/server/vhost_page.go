package server

import (
	_ "embed"
	"encoding/base64"
	"fmt"
	"html"
)

//go:embed golitespeed-logo.png
var logoPNG []byte

var logoDataURI = "data:image/png;base64," + base64.StdEncoding.EncodeToString(logoPNG)

func vhostErrorHTML(host string, suspended bool) string {
	title := "Site Not Found."
	msg := "This domain is not currently configured on this GoLiteSpeed server, or the hosting account has been removed."
	if suspended {
		title = "Account Suspended."
		msg = "This website has been temporarily suspended by the hosting administrator."
	}
	safeHost := html.EscapeString(host)
	if safeHost == "" {
		safeHost = "unknown host"
	}
	return fmt.Sprintf(`<!DOCTYPE html>
<html lang="en" class="dark">
<head>
  <meta charset="UTF-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1.0" />
  <title>%s — %s</title>
  <link rel="preconnect" href="https://fonts.googleapis.com" />
  <link rel="preconnect" href="https://fonts.gstatic.com" crossorigin />
  <link href="https://fonts.googleapis.com/css2?family=Outfit:wght@400;500;600;700;800&display=swap" rel="stylesheet" />
  <script src="https://cdn.tailwindcss.com"></script>
  <script>tailwind.config = { theme: { extend: { fontFamily: { sans: ['Outfit', 'sans-serif'] } } } }</script>
</head>
<body class="min-h-screen bg-slate-950 font-sans text-slate-100 antialiased flex flex-col items-center justify-between px-6 py-12 text-center relative overflow-hidden">
  <div class="pointer-events-none fixed inset-0 bg-[radial-gradient(ellipse_at_top,_rgba(56,189,248,0.18),_transparent_60%%)]"></div>
  <main class="relative my-auto max-w-3xl py-12 space-y-6 flex flex-col items-center">
    <img src="%s" alt="GoLiteSpeed" class="mx-auto h-16 w-auto sm:h-20" />
    <h1 class="text-5xl font-extrabold tracking-tight text-white sm:text-7xl leading-[1.05]">%s</h1>
    <p class="mx-auto max-w-2xl text-lg leading-relaxed text-slate-400 sm:text-2xl">%s</p>
    <a href="http://%s" class="font-mono text-base text-sky-400 underline-offset-4 hover:underline sm:text-lg">%s</a>
  </main>
  <footer class="relative w-full max-w-3xl border-t border-slate-800/80 pt-6 text-sm text-slate-500">
    Powered by GoLiteSpeed &amp; ServeHost
  </footer>
</body>
</html>
`, title, safeHost, logoDataURI, title, msg, safeHost, safeHost)
}
