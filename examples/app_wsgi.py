import time

from flask import Flask, request

app = Flask(__name__)


@app.route("/", methods=["GET", "POST"])
def home():
    return f"{len(request.get_data())}\n"


@app.get("/slow")
def slow():
    time.sleep(0.5)
    return "ok\n"
