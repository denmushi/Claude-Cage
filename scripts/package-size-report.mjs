import { appendFileSync, lstatSync, readdirSync } from "node:fs";
import { join } from "node:path";
import { isMainModule } from "./is-main-module.mjs";

// What an application folder is made of, largest parts first.
//
//   node scripts/package-size-report.mjs <folder> [--title <text>] [--package <installer>]
//
// Prints a Markdown table and, in GitHub Actions, adds it to the job summary,
// so every build shows where the bytes of each platform's package go. Sizes
// are of the files as installed; --package adds the compressed installer.
const MiB = 1024 * 1024;

// A folder as a tree of { name, size, children }, without following links.
export function measure(path, name = "") {
  const stat = lstatSync(path);
  if (!stat.isDirectory()) return { name, size: stat.isFile() ? stat.size : 0 };
  const children = readdirSync(path).map(entry => measure(join(path, entry), name ? `${name}/${entry}` : entry));
  return { name, size: children.reduce((sum, child) => sum + child.size, 0), children };
}

// The parts worth a row: a folder holding more than a fifth of the total is
// replaced by its contents, until the table is full; the rest is one row.
export function breakdown(tree, { rows = 14, share = 0.2 } = {}) {
  let parts = [...(tree.children ?? [])];
  const opened = new Set();
  for (;;) {
    const large = parts
      .filter(part => part.children?.length && !opened.has(part) && part.size > tree.size * share)
      .sort((a, b) => b.size - a.size)[0];
    if (!large || parts.length - 1 + large.children.length > rows) break;
    opened.add(large);
    parts = parts.filter(part => part !== large).concat(large.children);
  }
  parts.sort((a, b) => b.size - a.size);
  const shown = parts.filter(part => part.size >= tree.size * 0.01);
  const rest = parts.length - shown.length;
  const listed = shown.map(part => ({ name: part.children ? `${part.name}/` : part.name, size: part.size }));
  if (rest) listed.push({ name: `${rest} smaller ${rest === 1 ? "entry" : "entries"}`, size: tree.size - shown.reduce((sum, part) => sum + part.size, 0) });
  return listed;
}

const mib = size => (size / MiB).toFixed(1);

export function report(tree, { title, packageSize } = {}) {
  const lines = [`### ${title}`, "", "| Part | MiB | Share |", "| --- | ---: | ---: |"];
  for (const part of breakdown(tree)) {
    lines.push(`| \`${part.name}\` | ${mib(part.size)} | ${tree.size ? Math.round(part.size / tree.size * 100) : 0}% |`);
  }
  lines.push(`| **Installed** | **${mib(tree.size)}** | |`);
  if (packageSize !== undefined) lines.push(`| **Package** | **${mib(packageSize)}** | |`);
  return lines.join("\n") + "\n";
}

if (isMainModule(import.meta.url)) {
  const args = process.argv.slice(2);
  const option = name => {
    const index = args.indexOf(name);
    return index < 0 ? undefined : args.splice(index, 2)[1];
  };
  const title = option("--title");
  const packagePath = option("--package");
  if (args.length !== 1 || args[0].startsWith("--")) {
    console.error("Usage: node scripts/package-size-report.mjs <folder> [--title <text>] [--package <installer>]");
    process.exit(2);
  }
  const text = report(measure(args[0]), {
    title: title ?? "Package contents",
    packageSize: packagePath ? lstatSync(packagePath).size : undefined,
  });
  console.log(text);
  if (process.env.GITHUB_STEP_SUMMARY) appendFileSync(process.env.GITHUB_STEP_SUMMARY, text + "\n");
}
