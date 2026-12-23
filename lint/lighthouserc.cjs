// Lighthouse by Google, with the session that the browser tests have created.
const { cookies } = require("./results/session.json");

const base = process.env.BASE_URL ?? "http://127.0.0.1:8080";
const min = (minScore) => ["error", { minScore }];

module.exports = {
  ci: {
    collect: {
      url: ["/", "/sets/1", "/sets/1/parts", "/account"].map((path) => base + path),
      numberOfRuns: 1,
      settings: {
        chromeFlags: "--headless=new --no-sandbox",
        extraHeaders: JSON.stringify({ Cookie: cookies.map((c) => `${c.name}=${c.value}`).join("; ") }),
      },
    },
    assert: {
      assertions: {
        "categories:performance": ["warn", { minScore: 0.9 }],
        "categories:accessibility": min(0.95),
        "categories:best-practices": min(0.95),
        "categories:seo": min(0.95),
      },
    },
    upload: { target: "filesystem", outputDir: "results/lighthouse" },
  },
};
