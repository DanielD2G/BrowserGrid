FROM python:3.12-slim
WORKDIR /app

RUN apt-get update && apt-get install -y --no-install-recommends curl && rm -rf /var/lib/apt/lists/*

COPY requirements.txt .
RUN pip install --no-cache-dir -r requirements.txt

# Create data directory and copy webgl_data.db from the installed camoufox package.
RUN mkdir -p /app/data && python3 -c "\
import shutil; from pathlib import Path; import camoufox; \
src = Path(camoufox.__file__).parent / 'webgl' / 'webgl_data.db'; \
shutil.copy2(src, '/app/data/webgl_data.db') if src.exists() else None"

COPY . .

RUN useradd -r -m -s /bin/bash stealth \
    && chown -R stealth:stealth /app

USER stealth

EXPOSE 8484
CMD ["gunicorn", "-w", "2", "-b", "0.0.0.0:8484", "main:app"]
