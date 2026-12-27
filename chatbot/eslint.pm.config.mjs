import js from "@eslint/js";

// The upstream project did not define lint/type checking. This scoped lint
// validates the newly introduced member page without rewriting legacy UI code.
export default [
  {
    files: ["src/PMApp.jsx", "src/PMBackupStatus.jsx", "src/PMExecutionPanel.jsx","src/PMTaskContext.jsx", "src/PMCoordinationChecks.jsx", "src/PMMemberInbox.jsx", "src/PMImpactPlans.jsx","src/PMFixedReviews.jsx", "src/PMProjectOverview.jsx", "src/PMAcceptTask.jsx", "src/PMHandoffBrief.jsx", "src/PMKnowledge.jsx", "src/PMDelivery.jsx", "src/useProjectSnapshot.js"],
    languageOptions: {
      ecmaVersion: "latest",
      sourceType: "module",
      parserOptions: { ecmaFeatures: { jsx: true } },
      globals: {
        fetch: "readonly",
        location: "readonly", window: "readonly", URL: "readonly", URLSearchParams: "readonly", setInterval:"readonly", clearInterval:"readonly",
        crypto: "readonly",
        EventSource: "readonly",
        FormData: "readonly",
      },
    },
    rules: { ...js.configs.recommended.rules, "no-unused-vars":["error",{varsIgnorePattern:"^[A-Z]"}] },
  },
];
