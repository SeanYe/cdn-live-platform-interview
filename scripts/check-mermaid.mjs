#!/usr/bin/env node
/**
 * Validate every Mermaid fenced block in repository Markdown files.
 *
 * Supported fences:
 *   ```mermaid
 *   ~~~mermaid
 *
 * Requires Mermaid CLI (mmdc) on PATH. CI installs a pinned version.
 */
import fs from "node:fs";
import path from "node:path";
import os from "node:os";
import { spawnSync } from "node:child_process";

const root = process.cwd();
const ignored = new Set([".git", "node_modules", "dist", "build"]);
const markdownFiles = [];

function walk(dir) {
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    if (entry.isDirectory()) {
      if (!ignored.has(entry.name)) walk(path.join(dir, entry.name));
    } else if (entry.isFile() && entry.name.toLowerCase().endsWith(".md")) {
      markdownFiles.push(path.join(dir, entry.name));
    }
  }
}

function extractMermaid(source, file) {
  const lines = source.split(/\r?\n/);
  const blocks = [];
  const errors = [];

  for (let i = 0; i < lines.length; i++) {
    const opening = lines[i].match(/^(\`{3,}|~{3,})\s*mermaid(?:\s+.*)?\s*$/i);
    if (!opening) continue;

    const fence = opening[1];
    const marker = fence[0];
    const minLength = fence.length;
    const startLine = i + 1;
    const body = [];
    let closed = false;

    for (i++; i < lines.length; i++) {
      const closing = lines[i].match(/^\s*(\`{3,}|~{3,})\s*$/);
      if (closing && closing[1][0] === marker && closing[1].length >= minLength) {
        closed = true;
        break;
      }
      body.push(lines[i]);
    }

    if (!closed) {
      errors.push({ file, line: startLine, message: "Mermaid 代码块缺少匹配的结束围栏" });
      break;
    }
    blocks.push({ file, line: startLine, code: body.join("\n") });
  }

  return { blocks, errors };
}

walk(root);
markdownFiles.sort();

const allBlocks = [];
const failures = [];
for (const file of markdownFiles) {
  const relative = path.relative(root, file);
  const parsed = extractMermaid(fs.readFileSync(file, "utf8"), relative);
  allBlocks.push(...parsed.blocks);
  failures.push(...parsed.errors);
}

if (allBlocks.length === 0 && failures.length === 0) {
  console.log("未发现 Mermaid 代码块；格式校验无可执行对象。");
  process.exit(0);
}

const tempDir = fs.mkdtempSync(path.join(os.tmpdir(), "mermaid-check-"));
// GitHub-hosted Linux runners may block Chromium user namespaces. Mermaid CLI
// accepts Puppeteer launch arguments through this temporary config file.
const puppeteerConfig = path.join(tempDir, "puppeteer-config.json");
fs.writeFileSync(
  puppeteerConfig,
  JSON.stringify({ args: ["--no-sandbox", "--disable-setuid-sandbox"] }),
  "utf8",
);
try {
  for (let i = 0; i < allBlocks.length; i++) {
    const block = allBlocks[i];
    const input = path.join(tempDir, `diagram-${i + 1}.mmd`);
    const output = path.join(tempDir, `diagram-${i + 1}.svg`);
    fs.writeFileSync(input, block.code + "\n", "utf8");

    const result = spawnSync("mmdc", ["--input", input, "--output", output, "--quiet", "--puppeteerConfigFile", puppeteerConfig], {
      encoding: "utf8",
      maxBuffer: 10 * 1024 * 1024,
    });

    if (result.error || result.status !== 0) {
      const detail = [result.stderr, result.stdout, result.error?.message]
        .filter(Boolean)
        .join("\n")
        .trim();
      failures.push({
        file: block.file,
        line: block.line,
        message: detail || `mmdc exited with status ${result.status}`,
      });
    } else {
      console.log(`✓ ${block.file}:${block.line}`);
    }
  }
} finally {
  fs.rmSync(tempDir, { recursive: true, force: true });
}

if (failures.length) {
  console.error("\nMermaid 格式校验失败：");
  for (const failure of failures) {
    console.error(`✗ ${failure.file}:${failure.line} - ${failure.message}`);
  }
  process.exit(1);
}

console.log(`\nMermaid 格式校验通过：${allBlocks.length} 个代码块，扫描 ${markdownFiles.length} 个 Markdown 文件。`);
