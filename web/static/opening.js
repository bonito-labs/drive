// Stay independent of the app's imports so a missing module still leaves a way back.
const opening = document.getElementById("opening");
if (opening) {
  const reload = document.createElement("button");
  reload.type = "button";
  reload.className = "button primary";
  reload.textContent = "Reload page";
  // Preserve the whole URL, including a one-use sign-in link in its fragment.
  reload.addEventListener("click", () => location.reload());
  opening.append(reload);
}
