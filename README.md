# graceful-shutdown-test

Find the requests that your web server loses on every restart or deploy.

It starts your server, sends it SIGTERM while requests are at every stage, and reports which clients got no answer, and why. It works with any HTTP/1.1 server in any language.
