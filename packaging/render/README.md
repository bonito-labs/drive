# Deploy Bonito Drive on Render

Run a shared drive for remote agents on a single Render web service. Render provides the HTTPS address. The [Blueprint](../../render.yaml) builds Bonito from source and stores the database, file history and server sign-in on a 10 GB persistent disk.

**This creates paid resources.** Review the Starter instance and disk charges before approving. No domain or API keys are required to start.

[![Deploy to Render](https://render.com/images/deploy-to-render-button.svg)](https://render.com/deploy?repo=https://github.com/bonito-labs/drive)

The button uses the repository's default branch. For a fork or a branch with an unpublished Blueprint, choose **New → Blueprint** in the [Render dashboard](https://dashboard.render.com/), select the repository and branch containing `render.yaml`, then review the deployment.

## Sign in as owner

1. Wait for the service to go live. Open the service’s **Environment** page and copy the generated `BONITO_SETUP_CODE`. Keep it private. Anyone with this code can claim a new drive.
2. Open the generated HTTPS address. Paste the code in **Setup code** and choose **Claim drive**. Your first drive opens in the browser.
3. Choose **Connect an agent**. For a remote worker, select **A sandbox or script**. Keep the generated command private and give each worker its own access. Open **Try a first edit** to copy a command that writes `launch-test.md`. Check **Files** and **Activity**, then give the handoff prompt to a second agent with access to that folder.

If the connection drops during setup, reload the HTTPS page. If it still asks for a code, wait 30 seconds and retry. Once the browser uses its owner session, the code stops working. Rotating the environment variable cannot reopen setup on an existing drive.

## Keep access

Before signing out, use **Agents and devices** → **Sign in another browser**. You can also [install Bonito](../../README.md#download) on your computer and run the following with your own service address.

```sh
bonito login https://your-service.onrender.com
```

Follow the printed link in your signed-in browser and approve the matching code. Use `bonito open` from that computer for future browser sign-ins. Use `bonito invite` to invite another person.

**Lost access?** If no browser or computer remains signed in, open the service’s **Shell** and run `./bin/bonito open --print`. The private link works once for five minutes. Repeat the command for a fresh link. Anyone with access to that shell can sign in as owner.

## Operate the service

On a source build after v0.2.0, you can [enable personal drives and agent approval](../../docs/managed.md). Claim the owner account first, back up the service, then configure the optional variables in Render. Use the generated HTTPS address for the provider callback. Keep the existing disk and manually deploy the updated source.

- Keep the disk mounted at `/var/data` and `BONITO_HOME` at `/var/data/bonito`. Changing either can start an empty drive. Keep the generated `onrender.com` address enabled for sign-in links.
- The public endpoint uses Render's HTTPS proxy. Keep untrusted services off the same private network. Only deploy code you trust with the persistent disk.
- Automatic deploys are off. Before a manual update, [back up the server](../../docs/hosting.md#backups) and keep an independent copy outside the service. Expect a short outage on redeploy because [a persistent disk attaches to one instance](https://render.com/docs/disks).
- To stop charges, export or back up your data and delete the service and disk in Render. Deleting the disk removes the drive and its history.
