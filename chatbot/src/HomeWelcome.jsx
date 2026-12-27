import React from "react";
import HomeLogo from "./HomeLogo";
import "./home-welcome.css";

export default function HomeWelcome() {
  return (
    <div className="welcome home-welcome">
      <div className="home-welcome-lockup">
        <HomeLogo />
        <div className="home-welcome-copy">
          <h1 className="home-welcome-title" lang="en">MeldLoop</h1>
          <p className="home-welcome-subtitle">团队 AI 研发工作台</p>
        </div>
      </div>
    </div>
  );
}
