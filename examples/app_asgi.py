import asyncio

from fastapi import FastAPI, Request
from fastapi.responses import StreamingResponse

app = FastAPI()


@app.get("/")
async def home():
    return "ok"


@app.get("/slow")
async def slow():
    await asyncio.sleep(0.5)
    return "ok"


@app.post("/")
async def upload(request: Request):
    return len(await request.body())


@app.get("/events")
async def events():
    async def ticks():
        while True:
            yield "data: tick\n\n"
            await asyncio.sleep(0.1)

    return StreamingResponse(ticks(), media_type="text/event-stream")
