import { execFile } from "node:child_process";
import { promisify } from "node:util";

const run = promisify(execFile);

export default {
  id: "bellingua-gofmt",
  async setup(ctx) {
    await ctx.tool.hook("execute.after", async (event) => {
      if (event.status === "completed" && ["write", "edit", "patch"].includes(event.tool)) {
        await run("gofmt", ["-l", "-w", "cmd", "internal"], { cwd: ctx.location.project.directory });
      }
    });
  },
};
