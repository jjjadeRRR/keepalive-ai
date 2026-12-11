"""Small real service chain. All production failures return an error, never a fake quote."""
from datetime import datetime, timezone
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
import sys
import time
import urllib.request
from urllib.parse import parse_qs, urlparse

ROLE = os.getenv("SERVICE_ROLE", "orders")
PORT = int(os.getenv("PORT", "8080"))
DATABASE_PORT = int(os.getenv("DATABASE_PORT", "5432"))
LATENCY_MS = int(os.getenv("LATENCY_MS", "0"))
if ROLE not in ("orders", "storefront") or not 1 <= DATABASE_PORT <= 65535:
    raise ValueError("invalid service configuration")


def calculate_total(unit_price, quantity):
    return unit_price * quantity


def database_quote(sku="coffee", quantity=2, ready_only=False):
    import pg8000.dbapi
    connection = pg8000.dbapi.connect(host=os.getenv("DATABASE_HOST", "postgres"),
        port=DATABASE_PORT, user=os.getenv("DATABASE_USER", "shop"),
        password=open(os.getenv("DATABASE_PASSWORD_FILE", "/var/run/lab-db/password")).read().strip(),
        database=os.getenv("DATABASE_NAME", "shop"), timeout=2)
    try:
        cursor = connection.cursor()
        cursor.execute("SELECT sku, price_cents, currency FROM products WHERE sku = %s", (sku,))
        row = cursor.fetchone()
        if row is None:
            raise ValueError("unknown product")
        if ready_only:
            return None
        return {"sku": row[0], "quantity": quantity, "unit_price_cents": row[1],
                "total_cents": calculate_total(row[1], quantity), "currency": row[2]}
    finally:
        connection.close()


def downstream_quote():
    url = os.getenv("ORDERS_URL", "http://orders:8080") + "/quote?sku=coffee&quantity=2"
    with urllib.request.urlopen(url, timeout=3) as response:
        return json.load(response)


class Handler(BaseHTTPRequestHandler):
    def send_json(self, status, value):
        encoded = json.dumps(value, separators=(",", ":")).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(encoded)))
        self.end_headers()
        try:
            self.wfile.write(encoded)
        except (BrokenPipeError, ConnectionResetError):
            pass

    def do_GET(self):
        path = urlparse(self.path).path
        if path == "/healthz":
            self.send_json(200, {"status": "alive", "service": ROLE})
            return
        try:
            if path == "/readyz":
                database_quote(ready_only=True) if ROLE == "orders" else downstream_quote()
                self.send_json(200, {"status": "ready", "service": ROLE})
            elif ROLE == "orders" and path == "/quote":
                query = parse_qs(urlparse(self.path).query)
                quantity = int(query.get("quantity", ["2"])[0])
                if not 1 <= quantity <= 100:
                    self.send_json(400, {"error": "quantity must be between 1 and 100"})
                    return
                time.sleep(LATENCY_MS / 1000)
                self.send_json(200, database_quote(query.get("sku", ["coffee"])[0], quantity))
            elif ROLE == "storefront" and path == "/checkout":
                self.send_json(200, {"status": "ok", "checkout": downstream_quote()})
            else:
                self.send_json(404, {"error": "not found"})
        except Exception as error:
            # Exception classes and endpoint name aid diagnosis without logging credentials.
            print(json.dumps({"_time": datetime.now(timezone.utc).isoformat(), "service": ROLE,
                "level": "error", "path": path, "error_type": type(error).__name__,
                "_msg": str(error)}), flush=True)
            self.send_json(503 if path == "/readyz" else 500,
                           {"error": "dependency or application failure", "service": ROLE})

    def log_message(self, format, *args):
        print(json.dumps({"_time": datetime.now(timezone.utc).isoformat(), "service": ROLE,
              "_msg": format % args}), flush=True)


if __name__ == "__main__":
    print(json.dumps({"service": ROLE, "port": PORT, "_msg": "service starting"}), flush=True)
    ThreadingHTTPServer(("0.0.0.0", PORT), Handler).serve_forever()
