package php

import (
	"context"
	"net/http"
)

// Request describes a PHP execution request passed to a PHP backend (FastCGI or LSAPI).
type Request struct {
	Socket       string
	ScriptFile   string
	DocumentRoot string
	ScriptName   string
	HTTPRequest  *http.Request
}

// Backend abstracts PHP execution so FastCGI (PHP-FPM) and LSAPI (lsphp) share one interface.
type Backend interface {
	Execute(ctx context.Context, w http.ResponseWriter, req Request) error
	Close() error
}
