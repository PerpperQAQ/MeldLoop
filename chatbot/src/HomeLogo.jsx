import React from "react";
import mark from "../../web/favicon.svg";
import "./home-logo.css";

export default function HomeLogo({ size = 64 }) {
  return <img className="meldloop-mark" src={mark} width={size} height={size} alt="" />;
}
