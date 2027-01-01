// A server as most tutorials write it: nothing handles SIGTERM.
const http = require('node:http');

http.createServer((req, res) => {
  const answer = () => res.end('ok\n');
  if (req.url === '/slow') setTimeout(answer, 500);
  else if (req.method === 'POST') req.resume().on('end', answer);
  else answer();
}).listen(process.env.PORT || 8080);
