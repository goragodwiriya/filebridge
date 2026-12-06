"""Throwaway FTP/FTPS server for the FTP tests (needs pyftpdlib, pyopenssl).

    python ftpd.py <root> <port> plain
    python ftpd.py <root> <port> tls <cert-and-key.pem>
"""
import sys
from pyftpdlib.authorizers import DummyAuthorizer
from pyftpdlib.handlers import FTPHandler, TLS_FTPHandler
from pyftpdlib.servers import FTPServer
root, port, tls = sys.argv[1], int(sys.argv[2]), sys.argv[3] == "tls"
auth = DummyAuthorizer()
auth.add_user("tester", "secret", root, perm="elradfmwMT")
handler = TLS_FTPHandler if tls else FTPHandler
if tls:
    handler.certfile = sys.argv[4]
    handler.tls_control_required = True
    handler.tls_data_required = True
handler.authorizer = auth
handler.permit_privileged_ports = True
server = FTPServer(("127.0.0.1", port), handler)
server.max_cons = 64
server.serve_forever()
