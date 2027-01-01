# Deploy Bonito Drive on Render

Run a shared drive for remote agents on a single Render web service. Render provides the HTTPS address. The [Blueprint](../../render.yaml) builds Bonito from source and stores the database, file history and server sign-in on a 10 GB persistent disk.

**This creates paid resources.** Review the Starter instance and disk charges before approving. No domain or API keys are required to start.

[![Deploy to Render](https://render.com/images/deploy-to-render-button.svg)](https://render.com/deploy?repo=https://github.com/bonito-labs/drive)

The button uses the repository's default branch. For a fork or a branch with an unpublished Blueprint, choose **New → Blueprint** in the [Render dashboard](https://dashboard.render.com/), select the repository and branch containing `render.yaml`, then review the deployment.

## Sign in as owner

1. Wait until the service is live. In the dashboard, open the service's **Shell**.
2. Run `./bin/bonito open --print`. Open the printed HTTPS link in your browser. It works once for five minutes. Keep it private. Anyone with access to the service shell can sign in as owner.
3. In the console, open **Agents and devices** and choose **Connect an agent**. Give each worker its own access and limit it to the folder it needs.

To mount the drive on your own Mac or Linux computer, run `./bin/bonito invite --me` in the service shell. Run the printed join command on that computer with [Bonito installed](../../README.md#1-install). To invite another person, use `./bin/bonito invite` instead.

## Operate the service

- Keep the disk mounted at `/var/data` and `BONITO_HOME` at `/var/data/bonito`. Changing either can start an empty drive. Keep the generated `onrender.com` address enabled for sign-in links.
- The public endpoint uses Render's HTTPS proxy. Keep untrusted services off the same private network. Only deploy code you trust with the persistent disk.
- Automatic deploys are off. Before a manual update, [back up the server](../../README.md#backups) and keep an independent copy outside the service. Expect a short outage on redeploy because [a persistent disk attaches to one instance](https://render.com/docs/disks).
- To stop charges, export or back up your data and delete the service and disk in Render. Deleting the disk removes the drive and its history.
