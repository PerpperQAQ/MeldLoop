import React from "react";
import { createRoot } from "react-dom/client";
import PMApp from "./PMApp";
import "./styles.css";
import "./home.css";
import "./navigation.css";
import "../../web/app/hover-ink.css";
import "../../web/app/hover-ink.js";
import "./hui-tokens.css";
import "../../web/app/hui-controls.css";
import "../../web/app/hui-tooltip.js";
import "./navigation-motion.css";
import "./composer-context.css";
import "../../web/app/sliding-tabs.css";
import "./pm-client.css";

const theme = new URLSearchParams(location.search).get("theme");
if (theme === "dark" || theme === "light") {
  document.documentElement.dataset.theme = theme;
} else {
  const preference = window.matchMedia("(prefers-color-scheme: dark)");
  const applyTheme = () => { document.documentElement.dataset.theme = preference.matches ? "dark" : "light"; };
  applyTheme();
  preference.addEventListener("change", applyTheme);
}
class Boundary extends React.Component {
  state = { error: null };
  static getDerivedStateFromError(error) {
    return { error };
  }
  render() {
    return this.state.error ? (
      <div className="fatal-error">
        <h1>工作台暂时无法打开</h1>
        <p>{this.state.error.message}</p>
        <button onClick={() => location.reload()}>重新加载</button>
      </div>
    ) : (
      this.props.children
    );
  }
}
createRoot(document.getElementById("root")).render(
  <Boundary>
    <PMApp />
  </Boundary>,
);
