const http=require('node:http');
http.createServer((req,res)=>{const proxy=http.request({socketPath:'/ipc/model.sock',path:req.url,method:req.method,headers:req.headers},r=>{res.writeHead(r.statusCode,r.headers);r.pipe(res)});proxy.on('error',()=>{res.writeHead(503);res.end()});req.pipe(proxy)}).listen(4242,'127.0.0.1');
