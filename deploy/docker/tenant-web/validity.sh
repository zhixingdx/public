#!/bin/sh
# 宿主先从 env.json 移除上游地址并写入临时文件。只合并有效期模式，不改挂载的原始配置。
set -eu
njs -c '
import fs from "fs";
const path = "/tmp/oipivot-web-env.json";
const mode = process.env.TENANT_VALIDITY_MODE;
const env = JSON.parse(fs.readFileSync(path, "utf8"));
if (mode === "disabled") {
    if (env.extensions) delete env.extensions.tenantValidity;
} else if (mode === "local" || mode === "header") {
    if (!env.extensions) env.extensions = {};
    env.extensions.tenantValidity = mode;
} else {
    throw Error("TENANT_VALIDITY_MODE 仅支持 local、header 或 disabled");
}
fs.writeFileSync(path, JSON.stringify(env));
'
