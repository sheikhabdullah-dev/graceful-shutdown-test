// The usual advice: call server.close() on SIGTERM.
const http = require('node:http');

const server = http.createServer((req, res) => {
  const answer = () => res.end('ok\n');
  if (req.url === '/slow') setTimeout(answer, 500);
  else if (req.method === 'POST') req.resume().on('end', answer);
  else answer();
}).listen(process.env.PORT || 8080);

process.on('SIGTERM', () => server.close(() => process.exit(0)));
